package ai

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
)

var (
	// ErrClockoliJSONLCallback indicates a rejected complete line. Its cause is
	// intentionally not included: parser errors can contain transcript content.
	ErrClockoliJSONLCallback    = errors.New("JSONL record callback failed")
	ErrClockoliJSONLLineTooLong = errors.New("JSONL record exceeds size limit")
	ErrClockoliJSONLBudget      = errors.New("JSONL read budget reached")
)

type clockoliJSONLAppendKey struct{}

// WithClockoliJSONLAppend allows the collector to commit records from the
// opening file size while a writer appends. An exact prefix rehash is required
// when the file version changes. The default reader retains strict semantics.
func WithClockoliJSONLAppend(ctx context.Context) context.Context {
	return context.WithValue(ctx, clockoliJSONLAppendKey{}, true)
}

type clockoliJSONLBudget struct {
	Records int
	Bytes   int64
}

func defaultClockoliJSONLBudget() clockoliJSONLBudget {
	return clockoliJSONLBudget{Records: 10000, Bytes: 32 * 1024 * 1024}
}

// ClockoliJSONLCursor contains only source metadata, never transcript content
// or a path. Offset is the byte position after the last accepted newline.
// Persist it atomically with observations produced by the corresponding read.
// A zero cursor starts from the beginning of the file.
type ClockoliJSONLCursor struct {
	Offset       int64  `json:"offset"`
	PrefixSHA256 string `json:"prefix_sha256"`
	SourceSize   int64  `json:"source_size"`
	SourceID     string `json:"source_id"`
}

// ClockoliJSONLReadResult describes a read attempt. Reset means the prior
// cursor was invalidated; callers must replace, not merge, old observations.
// Partial means uncommitted trailing bytes or a blocking error remain. On an
// error, Cursor marks the last accepted line only if the source remained stable.
type ClockoliJSONLReadResult struct {
	Cursor  ClockoliJSONLCursor
	Reset   bool
	Partial bool
	// Verification is present only for authenticated, stable optimized reads.
	Verification ClockoliJSONLVerification
}

// ReadClockoliJSONLSource reads complete newline-terminated records from a
// read-only source. onLine receives the exact byte start offset, whether the
// previous cursor was reset, and ephemeral raw bytes (including newline),
// only for new complete lines; it must not retain, log, or persist them. The
// caller owns parsing and must commit the returned cursor and observations
// together. Each call accepts at most 10,000 complete lines and decodes at
// most 32 MiB of new source bytes; a budget stop is explicitly partial and
// retryable. A callback failure or oversized line blocks all later records;
// the returned cursor never skips over the gap. Errors never include the path,
// record bytes, or a callback error message.
func ReadClockoliJSONLSource(ctx context.Context, path string, previous ClockoliJSONLCursor, onLine func(start int64, reset bool, line []byte) error) (result ClockoliJSONLReadResult, returnErr error) {
	return readClockoliJSONLSourceWithBudget(ctx, path, previous, onLine, defaultClockoliJSONLBudget())
}

func readClockoliJSONLSourceWithBudget(ctx context.Context, path string, previous ClockoliJSONLCursor, onLine func(start int64, reset bool, line []byte) error, budget clockoliJSONLBudget) (result ClockoliJSONLReadResult, returnErr error) {
	return readClockoliJSONLSourceWithBudgetAndLineLimit(ctx, path, previous, onLine, budget, maxTranscriptLineSize)
}

// The larger line limit is selected only by the Claude adapter; the public
// reader and other agents retain their existing 10 MiB boundary.
func readClockoliJSONLSourceWithBudgetAndLineLimit(ctx context.Context, path string, previous ClockoliJSONLCursor, onLine func(start int64, reset bool, line []byte) error, budget clockoliJSONLBudget, lineLimit int) (result ClockoliJSONLReadResult, returnErr error) {
	return readClockoliJSONLSourceWithProof(ctx, path, previous, onLine, budget, lineLimit, ClockoliJSONLVerification{}, nil)
}

// readClockoliJSONLSourceWithProof is used only after a completed, authenticated
// prefix proof. The public path above retains its strict double rehash.
func readClockoliJSONLSourceWithProof(ctx context.Context, path string, previous ClockoliJSONLCursor, onLine func(start int64, reset bool, line []byte) error, budget clockoliJSONLBudget, lineLimit int, proof ClockoliJSONLVerification, key []byte) (result ClockoliJSONLReadResult, returnErr error) {
	return readClockoliJSONLSourceWithProofCodex(ctx, path, previous, onLine, budget, lineLimit, proof, key, false)
}

// codexLarge enables streaming, bounded projection only for Codex compaction
// lines. Other adapters keep their original strict line-size contract.
func readClockoliJSONLSourceWithProofCodex(ctx context.Context, path string, previous ClockoliJSONLCursor, onLine func(start int64, reset bool, line []byte) error, budget clockoliJSONLBudget, lineLimit int, proof ClockoliJSONLVerification, key []byte, codexLarge bool) (result ClockoliJSONLReadResult, returnErr error) {
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if onLine == nil || budget.Records <= 0 || budget.Bytes <= 0 || lineLimit <= 0 || previous.Offset < 0 || previous.SourceSize < 0 || previous.Offset > previous.SourceSize ||
		(previous.Offset > 0 && previous.PrefixSHA256 == "") {
		return result, errors.New("invalid JSONL source arguments")
	}
	fh, err := openClockoliSource(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result, os.ErrNotExist
		}
		return result, errors.New("open JSONL source failed")
	}
	defer fh.Close() //nolint:errcheck,gosec
	info, err := fh.Stat()
	if err != nil {
		return result, errors.New("stat JSONL source failed")
	}
	if !info.Mode().IsRegular() {
		return result, errors.New("JSONL source is not a regular file")
	}
	var verifiedVersion string
	var provenHash hash.Hash
	if proof != (ClockoliJSONLVerification{}) {
		provenHash, verifiedVersion, err = checkClockoliJSONLProof(fh, path, info, previous, proof, key)
		if err != nil {
			return ClockoliJSONLReadResult{Partial: true}, err
		}
	} else if key != nil {
		return ClockoliJSONLReadResult{Partial: true}, errors.New("missing JSONL prefix proof")
	}
	// Validate all exits, including callback failures and cancellation. A
	// replacement can leave the open handle valid but detach it from the path.
	allowAppend, _ := ctx.Value(clockoliJSONLAppendKey{}).(bool)
	var observedOffset int64
	var observedHash hash.Hash
	defer func() {
		if err := ctx.Err(); err != nil {
			// A cancelled caller must not wait for a full-file verification
			// pass. Discard the unverified cursor and retry from the prior one.
			result = ClockoliJSONLReadResult{Partial: true}
			returnErr = err
			return
		}
		end, statErr := fh.Stat()
		atPath, pathErr := os.Stat(path)
		same := statErr == nil && pathErr == nil && os.SameFile(info, end) && os.SameFile(end, atPath)
		changed := !same || end.Size() != info.Size() || !end.ModTime().Equal(info.ModTime()) ||
			atPath.Size() != info.Size() || !atPath.ModTime().Equal(info.ModTime())
		appendOnlyCandidate := changed && same && end.Size() > info.Size() && atPath.Size() >= end.Size() &&
			allowAppend && !result.Reset && observedOffset > 0 && observedOffset == result.Cursor.Offset &&
			(returnErr == nil || errors.Is(returnErr, ErrClockoliJSONLBudget))
		if appendOnlyCandidate || (!changed && observedHash != nil && observedOffset > 0) {
			if verifiedVersion != "" && !appendOnlyCandidate {
				version, versionErr := clockoliVerificationVersion(fh, path, info)
				changed = versionErr != nil || version != verifiedVersion
			} else {
				current := sha256.New()
				if _, seekErr := fh.Seek(0, io.SeekStart); seekErr != nil ||
					clockoliJSONLHashPrefix(ctx, fh, current, observedOffset) != nil ||
					hex.EncodeToString(current.Sum(nil)) != hex.EncodeToString(observedHash.Sum(nil)) {
					changed = true
				} else if appendOnlyCandidate {
					latest, latestErr := os.Stat(path)
					changed = latestErr != nil || !os.SameFile(info, latest) || latest.Size() < atPath.Size()
					if !changed {
						result.Partial = true
						verifiedVersion = ""
					}
				}
			}
		}
		if err := ctx.Err(); err != nil {
			result = ClockoliJSONLReadResult{Partial: true}
			returnErr = err
		} else if changed {
			result = ClockoliJSONLReadResult{Partial: true}
			returnErr = errors.New("JSONL source changed during read")
		} else if verifiedVersion != "" && observedHash != nil &&
			hex.EncodeToString(observedHash.Sum(nil)) == result.Cursor.PrefixSHA256 {
			aligned, ok := observedHash.(*clockoliAlignedHash)
			if ok && clockoliSafeHashState(aligned.state, result.Cursor.Offset) {
				result.Verification = ClockoliJSONLVerification{
					Offset: result.Cursor.Offset, HashState: hex.EncodeToString(aligned.state),
					Version: verifiedVersion, CursorSHA256: result.Cursor.PrefixSHA256,
				}
				result.Verification.MAC = clockoliVerificationMAC(result.Verification, key)
			}
		}
	}()
	identity, err := clockoliJSONLFileID(fh, info)
	if err != nil {
		return result, errors.New("identify JSONL source failed")
	}
	if identity != "" {
		// The durable cursor stores only a fixed-size fingerprint of the OS
		// file identity, never a device number, inode, or volume serial.
		digest := sha256.Sum256([]byte(identity))
		identity = hex.EncodeToString(digest[:])
	}
	result.Cursor.SourceSize = info.Size()
	result.Cursor.SourceID = identity
	fingerprint := hash.Hash(sha256.New())
	if provenHash != nil {
		state, decodeErr := hex.DecodeString(proof.HashState)
		if decodeErr != nil {
			return result, errors.New("invalid JSONL proof")
		}
		fingerprint = newClockoliAlignedHash(provenHash, state, previous.Offset)
	}
	// Re-hash the entire committed prefix, even for unchanged files. This
	// detects same-size historical edits rather than trusting timestamps.
	reset := previous.SourceSize > info.Size() || previous.Offset > info.Size() ||
		(previous.SourceID != "" && identity != "" && previous.SourceID != identity)
	if !reset && previous.Offset > 0 {
		if provenHash != nil {
			if _, err := fh.Seek(previous.Offset, io.SeekStart); err != nil {
				return result, errors.New("seek JSONL source failed")
			}
		} else {
			if err := clockoliJSONLHashPrefix(ctx, fh, fingerprint, previous.Offset); err != nil {
				return result, err
			}
		}
		reset = hex.EncodeToString(fingerprint.Sum(nil)) != previous.PrefixSHA256
	}
	if reset {
		result.Reset = true
		fingerprint = sha256.New()
		if _, err := fh.Seek(0, io.SeekStart); err != nil {
			return result, errors.New("seek JSONL source failed")
		}
	} else {
		result.Cursor.Offset = previous.Offset
	}
	result.Cursor.PrefixSHA256 = hex.EncodeToString(fingerprint.Sum(nil))
	observedHash = fingerprint
	observedOffset = result.Cursor.Offset
	if err := ctx.Err(); err != nil {
		result.Partial = true
		return result, err
	}

	// Limit the new portion only. Prefix verification is streaming and does
	// not decode or retain records; a resume can hash more than this budget.
	readStart := result.Cursor.Offset
	// A single compacted history or tool result can exceed a full page.
	// Only a fresh, full-sized Codex page may finish that first record.
	// The streaming projector checks cancellation on each 64 KiB fragment.
	page := &io.LimitedReader{R: fh, N: budget.Bytes}
	extend := codexLarge && budget.Bytes == defaultClockoliJSONLBudget().Bytes
	if extend {
		page.N = info.Size() - readStart
	} else if allowAppend {
		page.N = min(page.N, info.Size()-readStart)
	}
	reader := bufio.NewReaderSize(page, 64*1024)
	accepted := 0
	for {
		if err := ctx.Err(); err != nil {
			result.Partial = true
			return result, err
		}
		if (accepted == budget.Records || result.Cursor.Offset-readStart >= budget.Bytes) && result.Cursor.Offset < info.Size() {
			result.Partial = true
			return result, ErrClockoliJSONLBudget
		}
		var line []byte
		var consumed int
		var readErr error
		var hashCheckpoint codexHashCheckpoint
		if codexLarge {
			hashCheckpoint = checkpointCodexHash(fingerprint)
			line, consumed, readErr = clockoliCodexReadLine(ctx, reader, lineLimit, fingerprint)
			observedOffset = result.Cursor.Offset + int64(consumed)
		} else {
			line, readErr = clockoliJSONLReadLineWithLimit(ctx, reader, lineLimit)
			consumed = len(line)
		}
		if errors.Is(readErr, io.EOF) {
			if codexLarge {
				restoreCodexHash(fingerprint, hashCheckpoint)
				observedOffset = result.Cursor.Offset
			}
			result.Partial = result.Cursor.Offset < info.Size()
			if info.Size()-readStart > budget.Bytes {
				return result, ErrClockoliJSONLBudget
			}
			break
		}
		if readErr != nil {
			result.Partial = true
			return result, readErr
		}
		if err := ctx.Err(); err != nil {
			result.Partial = true
			return result, err
		}
		start := result.Cursor.Offset
		if !codexLarge {
			_, _ = fingerprint.Write(line)
			observedOffset = start + int64(consumed)
		}
		if err := onLine(start, result.Reset, line); err != nil {
			result.Partial = true
			if errors.Is(err, ErrClockoliJSONLBudget) {
				if codexLarge {
					restoreCodexHash(fingerprint, hashCheckpoint)
					observedOffset = result.Cursor.Offset
				}
				return result, ErrClockoliJSONLBudget
			}
			return result, ErrClockoliJSONLCallback
		}
		accepted++
		if extend && accepted == 1 {
			page.N = min(page.N, max(0, budget.Bytes-int64(consumed)-int64(reader.Buffered())))
		}
		result.Cursor.Offset = observedOffset
		result.Cursor.PrefixSHA256 = hex.EncodeToString(fingerprint.Sum(nil))
	}
	return result, nil
}

func clockoliJSONLHashPrefix(ctx context.Context, fh *os.File, h hash.Hash, n int64) error {
	buf := make([]byte, 64*1024)
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		length := int64(len(buf))
		if n < length {
			length = n
		}
		count, err := io.ReadFull(fh, buf[:int(length)])
		if err != nil {
			return errors.New("read JSONL prefix failed")
		}
		_, _ = h.Write(buf[:count])
		n -= int64(count)
	}
	return ctx.Err()
}

func clockoliJSONLReadLine(ctx context.Context, reader *bufio.Reader) ([]byte, error) {
	return clockoliJSONLReadLineWithLimit(ctx, reader, maxTranscriptLineSize)
}

func clockoliJSONLReadLineWithLimit(ctx context.Context, reader *bufio.Reader, lineLimit int) ([]byte, error) {
	var line []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunk, err := reader.ReadSlice('\n')
		if len(chunk) > lineLimit-len(line) {
			return nil, ErrClockoliJSONLLineTooLong
		}
		line = append(line, chunk...)
		if err == nil {
			return line, nil
		}
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		} // incomplete tail
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, errors.New("read JSONL source failed")
		}
	}
}
