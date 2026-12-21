package ai

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"
	"strconv"
)

// ClockoliJSONLVerification is an opaque, authenticated progress checkpoint.
// Persist it atomically with its matching cursor, in owner-private storage.
// A caller-supplied stable secret authenticates the SHA-256 continuation state;
// neither an unkeyed checksum nor a file timestamp authenticates a checkpoint.
type ClockoliJSONLVerification struct {
	Offset       int64  `json:"offset"`
	HashState    string `json:"hash_state"`
	Version      string `json:"version"`
	CursorSHA256 string `json:"cursor_sha256"`
	MAC          string `json:"mac"`
}

// SHA-256's binary encoding includes pending source bytes. Only persist its
// state at block boundaries; the unaligned suffix is re-read from the file.
type clockoliAlignedHash struct {
	h     hash.Hash
	state []byte
	count int64
}

func newClockoliAlignedHash(h hash.Hash, state []byte, count int64) *clockoliAlignedHash {
	return &clockoliAlignedHash{h: h, state: state, count: count}
}

func (a *clockoliAlignedHash) Write(p []byte) (int, error) {
	n := len(p)
	// Only the final complete SHA block boundary is persisted. Exporting
	// a state for each 64 bytes of a large tool result is unnecessary.
	tail := int((a.count + int64(n)) % sha256.BlockSize)
	if tail < n {
		_, _ = a.h.Write(p[:n-tail])
		a.state, _ = a.h.(encoding.BinaryMarshaler).MarshalBinary()
		p = p[n-tail:]
	}
	_, _ = a.h.Write(p)
	a.count += int64(n)
	return n, nil
}
func (a *clockoliAlignedHash) Sum(p []byte) []byte { return a.h.Sum(p) }
func (a *clockoliAlignedHash) Reset()              { a.h.Reset(); a.count = 0; a.state = nil }
func (a *clockoliAlignedHash) Size() int           { return a.h.Size() }
func (a *clockoliAlignedHash) BlockSize() int      { return a.h.BlockSize() }

func clockoliSafeHashState(state []byte, offset int64) bool {
	if len(state) != 108 || offset < 0 || state[0] != 's' || state[1] != 'h' || state[2] != 'a' || state[3] != 3 ||
		binary.BigEndian.Uint64(state[100:]) != uint64(offset-offset%sha256.BlockSize) {
		return false
	}
	for _, b := range state[36:100] {
		if b != 0 {
			return false
		}
	}
	return true
}

func clockoliRestoreHash(f *os.File, h hash.Hash, state []byte, offset int64) error {
	if !clockoliSafeHashState(state, offset) || h.(encoding.BinaryUnmarshaler).UnmarshalBinary(state) != nil {
		return ErrClockoliJSONLVerificationInvalid
	}
	boundary := offset - offset%sha256.BlockSize
	if _, err := f.Seek(boundary, io.SeekStart); err != nil {
		return errors.New("seek JSONL verification failed")
	}
	var tail [sha256.BlockSize - 1]byte
	if _, err := io.ReadFull(f, tail[:offset-boundary]); err != nil {
		return errors.New("read JSONL verification failed")
	}
	_, _ = h.Write(tail[:offset-boundary])
	return nil
}

// ErrClockoliJSONLPrefixMismatch means a complete bounded verification found
// different bytes at the committed cursor. Discard its old generation and
// replay from offset zero; never merge new records into the old generation.
var ErrClockoliJSONLPrefixMismatch = errors.New("JSONL committed prefix changed")

// A valid proof from an older physical version (including an append) must
// reverify its committed prefix from zero before any new records are parsed.
var ErrClockoliJSONLVerificationStale = errors.New("JSONL verification version changed")

// Without a dependable change counter, callers must use the strict reader;
// an unsupported platform is not evidence that a committed cursor is bad.
var ErrClockoliJSONLVerificationUnavailable = errors.New("JSONL physical verification unavailable")

// A corrupt or mismatched authenticated checkpoint may be discarded and
// replayed; a transient source I/O failure must not be mistaken for one.
var ErrClockoliJSONLVerificationInvalid = errors.New("invalid JSONL verification checkpoint")

func clockoliCursorPrefixDigest(cursor ClockoliJSONLCursor) string {
	if cursor.Offset == 0 && cursor.PrefixSHA256 == "" {
		return hex.EncodeToString(sha256.New().Sum(nil))
	}
	return cursor.PrefixSHA256
}

func clockoliVerificationMAC(s ClockoliJSONLVerification, key []byte) string {
	s.MAC = ""
	raw, _ := json.Marshal(s)
	h := hmac.New(sha256.New, key)
	_, _ = h.Write([]byte("clockoli-jsonl-prefix-v1\x00"))
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}

func clockoliVerificationVersion(f *os.File, path string, first os.FileInfo) (string, error) {
	current, e := f.Stat()
	if e != nil {
		return "", errors.New("stat JSONL verification failed")
	}
	atPath, e := os.Stat(path)
	if e != nil || !os.SameFile(first, current) || !os.SameFile(current, atPath) || current.Size() != first.Size() || atPath.Size() != first.Size() || !current.ModTime().Equal(first.ModTime()) || !atPath.ModTime().Equal(first.ModTime()) {
		return "", errors.New("JSONL source changed during verification")
	}
	a, ok := clockoliChangeClock(f, first)
	b, ok2 := clockoliChangeClock(f, current)
	c, ok3 := clockoliChangeClock(f, atPath)
	if !ok || !ok2 || !ok3 || a != b || b != c {
		if !ok || !ok2 || !ok3 {
			return "", ErrClockoliJSONLVerificationUnavailable
		}
		return "", errors.New("JSONL source changed during verification")
	}
	id, e := clockoliJSONLFileID(f, first)
	if e != nil {
		return "", errors.New("identify JSONL verification failed")
	}
	if id == "" {
		return "", ErrClockoliJSONLVerificationUnavailable
	}
	// Hash raw physical identity and change time; do not persist either.
	digest := sha256.Sum256([]byte(id + "\x00" + a + "\x00" + strconv.FormatInt(first.Size(), 10) + "\x00" + first.ModTime().UTC().String()))
	return hex.EncodeToString(digest[:]), nil
}

// VerifyClockoliJSONLPrefixChunk hashes at most maxBytes of the committed
// prefix per call. done is true only after the digest matches cursor. A
// changed physical version rejects the continuation; caller must discard it
// and restart at zero. The caller must still check version around the later
// parse; a completed proof is not a timeless permission to skip hashing.
func VerifyClockoliJSONLPrefixChunk(ctx context.Context, path string, cursor ClockoliJSONLCursor, previous ClockoliJSONLVerification, key []byte, maxBytes int64) (next ClockoliJSONLVerification, done bool, err error) {
	if ctx.Err() != nil {
		return next, false, ctx.Err()
	}
	if len(key) < 16 || maxBytes <= 0 || cursor.Offset < 0 || cursor.Offset > cursor.SourceSize || (cursor.Offset > 0 && len(cursor.PrefixSHA256) != 64) {
		return next, false, errors.New("invalid JSONL verification arguments")
	}
	digest := clockoliCursorPrefixDigest(cursor)
	expected, e := hex.DecodeString(digest)
	if e != nil || len(expected) != sha256.Size {
		return next, false, errors.New("invalid JSONL verification digest")
	}
	f, e := openClockoliSource(path)
	if e != nil {
		return next, false, errors.New("open JSONL verification failed")
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() < cursor.Offset {
		return next, false, errors.New("invalid JSONL verification source")
	}
	version, e := clockoliVerificationVersion(f, path, info)
	if e != nil {
		return next, false, e
	}
	h := sha256.New()
	offset := int64(0)
	var state []byte
	if previous != (ClockoliJSONLVerification{}) {
		mac, e := hex.DecodeString(previous.MAC)
		if e != nil || !hmac.Equal(mac, mustDecodeClockoliMAC(clockoliVerificationMAC(previous, key))) || previous.CursorSHA256 != cursor.PrefixSHA256 || previous.Offset < 0 || previous.Offset > cursor.Offset {
			return next, false, ErrClockoliJSONLVerificationInvalid
		}
		if previous.Version != version {
			return next, false, ErrClockoliJSONLVerificationStale
		}
		raw, e := hex.DecodeString(previous.HashState)
		if e != nil {
			return next, false, ErrClockoliJSONLVerificationInvalid
		}
		if e = clockoliRestoreHash(f, h, raw, previous.Offset); e != nil {
			return next, false, e
		}
		state = raw
		offset = previous.Offset
	}
	if state == nil {
		state, _ = h.(encoding.BinaryMarshaler).MarshalBinary()
	}
	aligned := newClockoliAlignedHash(h, state, offset)
	remaining := cursor.Offset - offset
	if remaining > maxBytes {
		remaining = maxBytes
	}
	if _, e = f.Seek(offset, io.SeekStart); e != nil {
		return next, false, errors.New("seek JSONL verification failed")
	}
	if e = clockoliJSONLHashPrefix(ctx, f, aligned, remaining); e != nil {
		return next, false, e
	}
	if ctx.Err() != nil {
		return next, false, ctx.Err()
	}
	after, e := clockoliVerificationVersion(f, path, info)
	if e != nil || after != version {
		return next, false, errors.New("JSONL source changed during verification")
	}
	offset += remaining
	if offset == cursor.Offset && !hmac.Equal(h.Sum(nil), expected) {
		return next, false, ErrClockoliJSONLPrefixMismatch
	}
	if !clockoliSafeHashState(aligned.state, offset) {
		return next, false, errors.New("invalid JSONL hash state")
	}
	next = ClockoliJSONLVerification{Offset: offset, HashState: hex.EncodeToString(aligned.state), Version: version, CursorSHA256: cursor.PrefixSHA256}
	next.MAC = clockoliVerificationMAC(next, key)
	return next, offset == cursor.Offset, nil
}

func mustDecodeClockoliMAC(s string) []byte { b, _ := hex.DecodeString(s); return b }

// checkClockoliJSONLProof revalidates the HMAC, cursor binding, and exact
// physical version before allowing the bounded parse to trust this proof.
func checkClockoliJSONLProof(f *os.File, path string, info os.FileInfo, cursor ClockoliJSONLCursor, proof ClockoliJSONLVerification, key []byte) (hash.Hash, string, error) {
	if len(key) < 16 || proof.Offset != cursor.Offset || proof.CursorSHA256 != cursor.PrefixSHA256 {
		return nil, "", errors.New("invalid JSONL proof")
	}
	mac, e := hex.DecodeString(proof.MAC)
	if e != nil || !hmac.Equal(mac, mustDecodeClockoliMAC(clockoliVerificationMAC(proof, key))) {
		return nil, "", errors.New("invalid JSONL proof")
	}
	version, e := clockoliVerificationVersion(f, path, info)
	if e != nil || version != proof.Version {
		return nil, "", errors.New("stale JSONL proof")
	}
	h := sha256.New()
	raw, e := hex.DecodeString(proof.HashState)
	if e != nil {
		return nil, "", errors.New("invalid JSONL proof")
	}
	if e = clockoliRestoreHash(f, h, raw, proof.Offset); e != nil || hex.EncodeToString(h.Sum(nil)) != clockoliCursorPrefixDigest(cursor) {
		return nil, "", errors.New("invalid JSONL proof")
	}
	return h, version, nil
}
