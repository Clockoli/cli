package ai

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync/atomic"
)

// CodexIndex is part of the private mapping cursor. A location is the
// physical line number, byte offset, byte length and purpose (0 for
// attribution, 1 for response accounting). It never contains message text.
type CodexIndex struct {
	Lines     int64
	Locations [][4]int64
	MAC       string
}
type codexIndexKey struct{}

// CaptureCodexIndex appends only accepted lines from this adapter page.
func CaptureCodexIndex(ctx context.Context, index *CodexIndex) context.Context {
	return context.WithValue(ctx, codexIndexKey{}, index)
}

func (i *CodexIndex) observe(e localCodexLine, start int64, length int) {
	i.Lines++
	purpose := int64(0)
	switch e.Type {
	case "session_meta":
	case "event_msg":
		switch e.Payload.Type {
		case "task_started", "task_complete", "turn_aborted", "user_message":
		default:
			return
		}
	case "response_item":
		if e.Payload.Type != "message" || e.Payload.Role != "user" {
			return
		}
	case "token_usage_record":
		purpose = 1
	default:
		return
	}
	i.Locations = append(i.Locations, [4]int64{i.Lines, start, int64(length), purpose})
}

func (i CodexIndex) signature(path, native string, c ClockoliJSONLCursor, key []byte) string {
	i.MAC = ""
	mac := hmac.New(sha256.New, key)
	_ = json.NewEncoder(mac).Encode([]any{"codex-locations-v1", path, native, c, i})
	return hex.EncodeToString(mac.Sum(nil))
}
func (i *CodexIndex) Seal(path, native string, c ClockoliJSONLCursor, key []byte) {
	i.MAC = i.signature(path, native, c, key)
}
func (i *CodexIndex) Valid(path, native string, c ClockoliJSONLCursor, key []byte) bool {
	return i != nil && len(key) == 32 && hmac.Equal([]byte(i.MAC), []byte(i.signature(path, native, c, key)))
}

type activeCodexIndex struct {
	path, version, digest string
	locations             [][4]int64
}

// Automatic mapping isolates one Codex file per batch. Replacing this
// optional accelerator cannot affect open readers. Each checks its own
// handle against the physical version and the path before and after use.
var activeCodex atomic.Pointer[activeCodexIndex]

func (i *CodexIndex) Activate(path, native string, c ClockoliJSONLCursor, v ClockoliJSONLVerification, key []byte) {
	if c.Offset != c.SourceSize || v.Offset != c.Offset || v.Version == "" || v.CursorSHA256 != c.PrefixSHA256 || !i.Valid(path, native, c, key) || v.MAC != clockoliVerificationMAC(v, key) {
		return
	}
	activeCodex.Store(&activeCodexIndex{path, v.Version, c.PrefixSHA256, i.Locations})
}

type CodexReader struct {
	index *activeCodexIndex
	f     *os.File
	info  os.FileInfo
	pos   int
	usage bool
}

func IndexedCodex(f *os.File, usage bool) *CodexReader {
	i := activeCodex.Load()
	if i == nil || i.path != f.Name() {
		return nil
	}
	info, e := f.Stat()
	if e != nil {
		return nil
	}
	r := &CodexReader{index: i, f: f, info: info, usage: usage}
	if _, e := r.Digest(); e != nil {
		return nil
	}
	return r
}
func (r *CodexReader) Digest() (string, error) {
	if version, e := clockoliVerificationVersion(r.f, r.index.path, r.info); e != nil || version != r.index.version {
		return "", errors.New("Codex source changed")
	}
	return r.index.digest, nil
}
func (r *CodexReader) Next() (int, int64, []byte, error) {
	for r.pos < len(r.index.locations) {
		loc := r.index.locations[r.pos]
		r.pos++
		if loc[3] != 0 && !r.usage {
			continue
		}
		if loc[2] < 1 || loc[2] > maxTranscriptLineSize || loc[1] < 0 || loc[1] > r.info.Size()-loc[2] {
			return 0, 0, nil, errors.New("invalid Codex location")
		}
		raw := make([]byte, loc[2])
		if _, e := r.f.ReadAt(raw, loc[1]); e != nil || raw[len(raw)-1] != '\n' {
			return 0, 0, nil, errors.New("invalid Codex location")
		}
		return int(loc[0]), loc[1], raw, nil
	}
	if _, err := r.Digest(); err != nil {
		return 0, 0, nil, err
	}
	return 0, 0, nil, io.EOF
}
