// Package attributionopencode bridges the opt-in collector's pinned SQLite
// projection into the existing source-index, corpus and native activity path.
// It never reads JSON fallback content or projects assistant/tool text.
package attributionopencode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/pkg/ai"
)

type User struct {
	SessionID, MessageID string
	Ordinal              int64
	Text                 string
	Timestamp            string
}
type Snapshot struct {
	Users       []User
	Records     []ai.LocalActivityRecord
	Sessions    map[string]bool
	Cursor      ai.ClockoliJSONLCursor
	Fingerprint string
}

var errSnapshot = errors.New("OpenCode direct-user snapshot unavailable")

// Fingerprint covers the full bounded metadata projection and direct-user text,
// not just the SQLite main-file identity: committed WAL changes can retain the
// collector cursor while changing a direct-user request.
func Read(ctx context.Context, path string) (Snapshot, error) {
	if !filepath.IsAbs(path) || ctx.Err() != nil {
		return Snapshot{}, errSnapshot
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := ai.ReadLocalOpenCodeSQLiteDirectUserText(ctx, ai.LocalActivitySource{Harness: "opencode", Type: "sqlite", Path: path})
	if err != nil || !result.Read.Reset || result.Read.Partial || result.Read.Cursor.SourceID == "" || result.Read.Cursor.SourceSize < 0 {
		return Snapshot{}, errSnapshot
	}
	s := Snapshot{Sessions: make(map[string]bool), Cursor: result.Read.Cursor, Records: result.Read.Records}
	h := sha256.New()
	enc := json.NewEncoder(h)
	if enc.Encode(result.Read.Cursor) != nil {
		return Snapshot{}, errSnapshot
	}
	seen := make(map[ai.OpenCodeDirectUserKey]bool)
	for _, r := range result.Read.Records {
		if r.SessionID == "" || r.NativeKey == "" || r.Offset <= 0 || r.Timestamp.IsZero() {
			return Snapshot{}, errSnapshot
		}
		s.Sessions[r.SessionID] = true
		key := ai.OpenCodeDirectUserKey{SessionID: r.SessionID, MessageID: r.NativeKey, Ordinal: r.Offset}
		if enc.Encode(struct {
			Session, Message, Kind, Role, Status, Timestamp string
			Ordinal                                         int64
		}{r.SessionID, r.NativeKey, r.Kind, r.Role, r.Status, r.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z"), r.Offset}) != nil {
			return Snapshot{}, errSnapshot
		}
		if r.Role != "user" {
			continue
		}
		text, ok := result.Text[key]
		if !ok || text == "" || seen[key] {
			return Snapshot{}, errSnapshot
		}
		seen[key] = true
		u := User{r.SessionID, r.NativeKey, r.Offset, text, r.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z")}
		s.Users = append(s.Users, u)
		if enc.Encode(u) != nil {
			return Snapshot{}, errSnapshot
		}
	}
	if len(seen) != len(result.Text) {
		return Snapshot{}, errSnapshot
	}
	s.Fingerprint = hex.EncodeToString(h.Sum(nil))
	return s, nil
}
func Verify(fingerprint string, s Snapshot) error {
	if fingerprint == "" || s.Fingerprint != fingerprint {
		return errSnapshot
	}
	return nil
}
