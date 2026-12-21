package ai

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
)

// CommittedJSONL is a per-pass view of bytes authenticated by the collector.
// Readers never see the uncollected suffix. A physical version is only an
// optimization for repeated validation, never a substitute for the digest.
type CommittedJSONL struct {
	path    string
	cursor  ClockoliJSONLCursor
	version string
	Bytes   int64
}

var ErrCommittedJSONLChanged = errors.New("committed JSONL prefix changed")

func NewCommittedJSONL(path string, cursor ClockoliJSONLCursor) *CommittedJSONL {
	return &CommittedJSONL{path: path, cursor: cursor}
}

func (p *CommittedJSONL) Offset() int64  { return p.cursor.Offset }
func (p *CommittedJSONL) Digest() string { return p.cursor.PrefixSHA256 }

func (p *CommittedJSONL) open() (*os.File, os.FileInfo, error) {
	if p.cursor.Offset <= 0 || p.cursor.Offset > p.cursor.SourceSize || len(p.cursor.PrefixSHA256) != 64 || len(p.cursor.SourceID) != 64 {
		return nil, nil, ErrCommittedJSONLChanged
	}
	f, err := openClockoliSource(p.path)
	if err != nil {
		return nil, nil, ErrCommittedJSONLChanged
	}
	info, err := f.Stat()
	atPath, pathErr := os.Lstat(p.path)
	if err == nil && pathErr == nil && info.Mode().IsRegular() && atPath.Mode().IsRegular() &&
		os.SameFile(info, atPath) && info.Size() >= p.cursor.SourceSize && atPath.Size() >= p.cursor.SourceSize {
		id, idErr := clockoliJSONLFileID(f, info)
		if idErr == nil && id != "" {
			sum := sha256.Sum256([]byte(id))
			if hex.EncodeToString(sum[:]) == p.cursor.SourceID {
				var last [1]byte
				if _, err := f.ReadAt(last[:], p.cursor.Offset-1); err == nil && last[0] == '\n' {
					return f, info, nil
				}
			}
		}
	}
	f.Close()
	return nil, nil, ErrCommittedJSONLChanged
}

func (p *CommittedJSONL) finish(f *os.File, before os.FileInfo, version, digest string) error {
	if digest != p.cursor.PrefixSHA256 {
		return ErrCommittedJSONLChanged
	}
	current, info, err := p.open()
	if err != nil {
		return err
	}
	defer current.Close()
	if !os.SameFile(before, info) {
		return ErrCommittedJSONLChanged
	}
	after, _ := clockoliVerificationVersion(f, p.path, before)
	p.version = ""
	if version != "" && version == after {
		p.version = after
	}
	return nil
}

func (p *CommittedJSONL) Verify(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, info, err := p.open()
	if err != nil {
		return err
	}
	defer f.Close()
	version, _ := clockoliVerificationVersion(f, p.path, info)
	if version != "" && version == p.version {
		return nil
	}
	h := sha256.New()
	p.Bytes += p.cursor.Offset
	if err := clockoliJSONLHashPrefix(ctx, f, h, p.cursor.Offset); err != nil {
		return err
	}
	return p.finish(f, info, version, hex.EncodeToString(h.Sum(nil)))
}

// Walk verifies exactly the bytes that the parser consumed. No callback result
// may be used if the walk fails. Codex uses its existing large-record projector.
func (p *CommittedJSONL) Walk(ctx context.Context, codex bool, visit func(int64, []byte) error) error {
	f, info, err := p.open()
	if err != nil {
		return err
	}
	defer f.Close()
	version, _ := clockoliVerificationVersion(f, p.path, info)
	r := bufio.NewReaderSize(io.NewSectionReader(f, 0, p.cursor.Offset), 64<<10)
	h := sha256.New()
	for off := int64(0); off < p.cursor.Offset; {
		var raw []byte
		var n int
		if codex {
			raw, n, err = clockoliCodexReadLine(ctx, r, maxTranscriptLineSize, h)
		} else {
			raw, err = clockoliJSONLReadLineWithLimit(ctx, r, maxClaudeTranscriptLineSize)
			n = len(raw)
			_, _ = h.Write(raw)
		}
		p.Bytes += int64(n)
		if err != nil {
			return err
		}
		if n <= 0 || int64(n) > p.cursor.Offset-off {
			return ErrCommittedJSONLChanged
		}
		if err := visit(off, raw); err != nil {
			return err
		}
		off += int64(n)
	}
	return p.finish(f, info, version, hex.EncodeToString(h.Sum(nil)))
}
