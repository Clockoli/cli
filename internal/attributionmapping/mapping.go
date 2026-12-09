// Package attributionmapping binds sealed native activity aliases to already
// collected, source-owned evidence. It never guesses an observation by time.
package attributionmapping

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributioncorpus"
	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

var ErrUnsupported = errors.New("attributionmapping: exact source mapping unsupported")
var ErrMismatch = errors.New("attributionmapping: exact identity or evidence mismatch")

type Source struct {
	Agent           string
	SourcePath      string // Explicit sealed native source; never returned or logged.
	NativeSessionID string // Required for Hermes and Claude source-map entries.
	SHA256          string // Digest of the sealed file, checked before and after mapping.
}
type Config struct {
	ActivityDB            string            // Immutable, sidecar-free native activity SQLite.
	ActivitySHA256        string            // Digest of the immutable activity snapshot.
	Sources               map[string]Source // Native source_id -> explicit source-map entry.
	IdentityKey, AliasKey []byte
	Store                 *activitystore.Store // Existing read-only store handle.
}
type Mapping struct {
	ActivityAlias   string                    `json:"-"`
	EventAlias      string                    `json:"-"`
	EvidenceID      string                    `json:"-"`
	SourceID        string                    `json:"-"` // Collected source identity, not port source alias.
	NativeSourceID  string                    `json:"-"`
	LogicalAlias    string                    `json:"-"`
	NativeTurnAlias string                    `json:"-"` // Port metadata only; never synthesized as collector turn.
	Cursor          activitystore.CursorState `json:"-"`
}
type activity struct{ alias, event, agent, logical, utc, turn, source string }

type nativeCandidate struct{ evidence, turn, logical string }

func nativeAlias(key []byte, prefix, domain string, parts ...string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(domain))
	for _, part := range parts {
		mac.Write([]byte{0})
		mac.Write([]byte(part))
	}
	return prefix + hex.EncodeToString(mac.Sum(nil))[:24]
}

func sealed(path, expected string, sqlite bool) error {
	if path == "" || len(expected) != 64 {
		return ErrUnsupported
	}
	if sqlite {
		if err := ai.CheckHermesSourceSealed(path); err != nil {
			return ErrUnsupported
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return ErrUnsupported
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return ErrUnsupported
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return ErrUnsupported
	}
	if hex.EncodeToString(h.Sum(nil)) != expected {
		return ErrMismatch
	}
	return nil
}
func openImmutable(path string) (*sql.DB, error) {
	if err := ai.CheckHermesSourceSealed(path); err != nil {
		return nil, ErrUnsupported
	}
	if path == "" {
		return nil, ErrUnsupported
	}
	u := "file:" + filepath.ToSlash(path) + "?mode=ro&immutable=1"
	db, err := sql.Open("sqlite", u)
	if err != nil {
		return nil, ErrUnsupported
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("pragma query_only=on"); err != nil {
		db.Close()
		return nil, ErrUnsupported
	}
	return db, nil
}

// Build returns no partial mapping: every activity must have an exact native
// locator and one matching live observation from a complete collected source.
// ErrUnsupported means the supplied source or current API cannot prove this.
func Build(ctx context.Context, c Config) (map[string]Mapping, error) {
	if c.Store == nil || c.ActivityDB == "" || len(c.IdentityKey) == 0 || len(c.AliasKey) == 0 || len(c.Sources) == 0 {
		return nil, ErrUnsupported
	}
	if err := sealed(c.ActivityDB, c.ActivitySHA256, true); err != nil {
		return nil, err
	}
	db, err := openImmutable(c.ActivityDB)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `select activity_alias,event_alias,agent,logical_alias,utc,coalesce(native_turn_alias,''),source_id from activities order by source_id,event_alias`)
	if err != nil {
		return nil, ErrUnsupported
	}
	activities := map[string][]activity{}
	used := map[string]bool{}
	for rows.Next() {
		var v activity
		if err = rows.Scan(&v.alias, &v.event, &v.agent, &v.logical, &v.utc, &v.turn, &v.source); err != nil {
			break
		}
		if v.alias == "" || v.event == "" || v.source == "" || used[v.alias] || v.alias != nativeAlias(c.AliasKey, "A", "activity", v.event) {
			err = ErrMismatch
			break
		}
		used[v.alias] = true
		activities[v.source] = append(activities[v.source], v)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, ErrMismatch
	}
	// The store's keyset scan is stable within each page. Index complete native
	// evidence once; rescanning the entire store per alias is quadratic on a
	// normal multi-source cohort and can stall publication after inference.
	observations := map[string]activitystore.ReconciliationObservation{}
	afterMS, afterID := int64(0), ""
	for {
		page, e := c.Store.ListReconciliationObservations(ctx, afterMS, afterID, 100)
		if e != nil {
			return nil, ErrUnsupported
		}
		for _, row := range page {
			observations[row.ID] = row
			if len(observations) > 1000000 {
				return nil, ErrUnsupported
			}
		}
		if len(page) < 100 {
			break
		}
		last := page[len(page)-1]
		afterMS, afterID = last.TimestampMS, last.ID
	}
	result := map[string]Mapping{}
	matched := map[string]bool{}
	for native, group := range activities {
		s, ok := c.Sources[native]
		if !ok || s.Agent != group[0].agent || s.SourcePath == "" {
			return nil, fmt.Errorf("%w: source_inventory", ErrUnsupported)
		}
		for _, v := range group {
			if v.agent != s.Agent {
				return nil, ErrMismatch
			}
		}
		if s.Agent != "codex" && s.Agent != "hermes" && s.Agent != "claude" && s.Agent != "opencode" {
			return nil, ErrUnsupported
		}
		if s.Agent == "claude" && s.NativeSessionID == "" {
			return nil, ErrUnsupported
		}
		var openCodeSnapshot attributionopencode.Snapshot
		if s.Agent == "opencode" {
			if s.NativeSessionID == "" {
				return nil, ErrUnsupported
			}
			openCodeSnapshot, err = attributionopencode.Read(ctx, s.SourcePath)
			if err != nil || attributionopencode.Verify(s.SHA256, openCodeSnapshot) != nil || !openCodeSnapshot.Sessions[s.NativeSessionID] {
				return nil, ErrMismatch
			}
		} else if err = sealed(s.SourcePath, s.SHA256, s.Agent == "hermes"); err != nil {
			return nil, fmt.Errorf("%w: source_seal", err)
		}
		typ := "jsonl"
		if s.Agent == "hermes" || s.Agent == "opencode" {
			typ = "sqlite"
		}
		sourceID, e := c.Store.SourceID(s.Agent, typ, s.SourcePath)
		if e != nil {
			return nil, fmt.Errorf("%w: source_id", ErrUnsupported)
		}
		cursor, found, e := c.Store.Cursor(ctx, sourceID)
		if e != nil || !found || cursor.Status != "complete" || cursor.Generation < 1 {
			return nil, fmt.Errorf("%w: source_cursor", ErrUnsupported)
		}
		if s.Agent == "opencode" {
			fingerprint, fingerprintErr := activitycollect.OpenCodeMetadataFingerprint(c.Store, sourceID, openCodeSnapshot.Records)
			if fingerprintErr != nil || fingerprint != cursor.Fingerprint || cursor.Offset != 0 || cursor.SourceSize != openCodeSnapshot.Cursor.SourceSize || cursor.SourceIdentity != c.Store.ScopedID("opencode-physical-main-file", openCodeSnapshot.Cursor.SourceID) {
				return nil, ErrMismatch
			}
		} else {
			info, e := os.Stat(s.SourcePath)
			if e != nil || cursor.Offset != info.Size() || cursor.SourceSize != info.Size() {
				return nil, fmt.Errorf("%w: source_eof", ErrUnsupported)
			}
		}
		if s.Agent == "codex" && cursor.Fingerprint != s.SHA256 {
			return nil, fmt.Errorf("%w: codex_prefix", ErrUnsupported) // Missing exact collected JSONL prefix.
		}
		if s.Agent == "codex" && ai.VerifyLocalCodexContextSource(ctx, ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: s.SourcePath}, ai.ClockoliJSONLCursor{
			Offset: cursor.Offset, SourceSize: cursor.SourceSize, PrefixSHA256: cursor.Fingerprint, SourceID: cursor.SourceIdentity,
		}) != nil {
			return nil, fmt.Errorf("%w: codex_physical_identity", ErrUnsupported) // Hash alone does not attest the physical file.
		}
		if s.Agent == "claude" {
			if cursor.Fingerprint != s.SHA256 || cursor.SourceIdentity == "" {
				return nil, ErrMismatch
			}
			read, e := ai.ReadLocalClaudeSource(ctx, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: s.SourcePath}, ai.ClockoliJSONLCursor{
				Offset: cursor.Offset, SourceSize: cursor.SourceSize, PrefixSHA256: cursor.Fingerprint, SourceID: cursor.SourceIdentity,
			})
			if e != nil || read.Partial || read.Reset || read.Cursor.SourceID != cursor.SourceIdentity || read.Cursor.Offset != cursor.Offset {
				return nil, fmt.Errorf("%w: claude_physical_identity", ErrUnsupported)
			}
		}
		if s.Agent == "hermes" {
			if cursor.SourceIdentity == "" {
				return nil, fmt.Errorf("%w: hermes_identity", ErrUnsupported)
			}
			var physical string
			e := ai.StreamLocalHermesSnapshotWithInfo(ctx, s.SourcePath, func(info ai.LocalHermesSnapshotInfo) error {
				physical = c.Store.ScopedID("hermes-file", info.SourceIdentity)
				if info.SourceSize != cursor.SourceSize || physical != cursor.SourceIdentity {
					return ErrMismatch
				}
				return nil
			}, func([]ai.LocalHermesRow) error { return nil }, func([]ai.LocalHermesSessionRow) error { return nil })
			if e != nil {
				if errors.Is(e, ErrMismatch) {
					return nil, ErrMismatch
				}
				return nil, fmt.Errorf("%w: hermes_snapshot", ErrUnsupported)
			}
			if physical != cursor.SourceIdentity {
				return nil, ErrMismatch
			}
		}
		candidates := map[string]nativeCandidate{}
		if s.Agent == "codex" {
			candidates, err = codexCandidates(ctx, s, c.IdentityKey, c.AliasKey, native, sourceID, c.Store)
		} else if s.Agent == "hermes" {
			candidates, err = hermesCandidates(ctx, s, c.IdentityKey, c.AliasKey, native, sourceID, c.Store)
		} else if s.Agent == "opencode" {
			candidates, err = openCodeCandidates(openCodeSnapshot, s, c.IdentityKey, c.AliasKey, native, sourceID, c.Store)
		} else {
			candidates, err = claudeCandidates(ctx, s, c.IdentityKey, c.AliasKey, native, sourceID, c.Store)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %s_native_candidate", err, s.Agent)
		}
		// Only the exact event alias from the sealed source may identify a row.
		for _, v := range group {
			candidate, ok := candidates[v.event]
			id := candidate.evidence
			if !ok || id == "" || matched[id] || v.turn != candidate.turn || candidate.logical != "" && v.logical != candidate.logical {
				return nil, ErrMismatch
			}
			matched[id] = true
			stamp, e := time.Parse("2006-01-02T15:04:05.000Z", v.utc)
			if e != nil {
				return nil, ErrMismatch
			}
			expected := stamp.UnixMilli()
			o, found := observations[id]
			if !found || o.SourceID != sourceID || o.TimestampMS != expected || o.Kind != "message" || o.Role != "user" || o.SourceCursor != cursor {
				return nil, ErrMismatch
			}
			result[v.alias] = Mapping{ActivityAlias: v.alias, EventAlias: v.event, EvidenceID: id, SourceID: sourceID, NativeSourceID: native, LogicalAlias: v.logical, NativeTurnAlias: v.turn, Cursor: cursor}
		}
		if s.Agent == "opencode" {
			after, afterErr := attributionopencode.Read(ctx, s.SourcePath)
			if afterErr != nil || attributionopencode.Verify(s.SHA256, after) != nil {
				return nil, ErrMismatch
			}
		} else if err = sealed(s.SourcePath, s.SHA256, s.Agent == "hermes"); err != nil {
			return nil, err
		}
		current, ok, e := c.Store.Cursor(ctx, sourceID)
		if e != nil || !ok || current != cursor {
			return nil, ErrMismatch
		}
	}
	if err := sealed(c.ActivityDB, c.ActivitySHA256, true); err != nil {
		return nil, err
	}
	return result, nil
}
func openCodeCandidates(snapshot attributionopencode.Snapshot, s Source, idKey, aliasKey []byte, native, sourceID string, store *activitystore.Store) (map[string]nativeCandidate, error) {
	result := make(map[string]nativeCandidate)
	for _, user := range snapshot.Users {
		if user.SessionID != s.NativeSessionID {
			continue
		}
		locator := "message:" + user.MessageID + ":" + strconv.FormatInt(user.Ordinal, 10)
		event := attributioncorpus.IdentityEvent(idKey, "opencode", native, locator)
		alias := attributioncorpus.DigestAlias(aliasKey, "E", event)
		message := store.ScopedID("opencode-message", sourceID, user.SessionID, user.MessageID)
		evidence := store.ScopedID("observation", sourceID, message)
		if result[alias].evidence != "" {
			return nil, ErrMismatch
		}
		result[alias] = nativeCandidate{evidence: evidence}
	}
	return result, nil
}

func codexCandidates(ctx context.Context, s Source, idKey, aliasKey []byte, native, sourceID string, store *activitystore.Store) (map[string]nativeCandidate, error) {
	f, e := os.Open(s.SourcePath)
	if e != nil {
		return nil, ErrUnsupported
	}
	defer f.Close()
	r := bufio.NewReader(f)
	result := map[string]nativeCandidate{}
	var offset int64
	line := 0
	session := ""
	delegated := false
	active := ""
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		raw, err := r.ReadBytes('\n')
		if len(raw) == 0 && err == io.EOF {
			break
		}
		if err != nil && err != io.EOF {
			return nil, ErrUnsupported
		}
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			return nil, ErrUnsupported
		}
		line++
		var rec struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Payload   struct {
				ID             string          `json:"id"`
				Type           string          `json:"type"`
				Role           string          `json:"role"`
				ParentThreadID string          `json:"parent_thread_id"`
				ForkedFromID   string          `json:"forked_from_id"`
				ThreadSource   string          `json:"thread_source"`
				Source         json.RawMessage `json:"source"`
				TurnID         string          `json:"turn_id"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &rec) != nil {
			return nil, ErrUnsupported
		}
		if rec.Type == "session_meta" {
			if rec.Payload.ID != "" {
				session = rec.Payload.ID
			}
			var origin map[string]json.RawMessage
			_ = json.Unmarshal(rec.Payload.Source, &origin)
			if rec.Payload.ParentThreadID != "" || rec.Payload.ForkedFromID != "" || rec.Payload.ThreadSource == "guardian_review" || len(origin["subagent"]) > 0 || len(origin["internal"]) > 0 {
				delegated = true
			}
		}
		if rec.Type == "event_msg" && rec.Payload.TurnID != "" {
			switch rec.Payload.Type {
			case "task_started":
				active = rec.Payload.TurnID
			case "task_complete", "turn_aborted":
				if active == rec.Payload.TurnID {
					active = ""
				}
			}
		}
		if rec.Type == "response_item" && rec.Payload.Type == "message" && rec.Payload.Role == "user" {
			if session == "" || delegated {
				return nil, ErrUnsupported
			}
			if _, e := time.Parse(time.RFC3339Nano, rec.Timestamp); e != nil {
				return nil, ErrUnsupported
			}
			event := attributioncorpus.IdentityEvent(idKey, "codex", native, "line:"+strconv.Itoa(line))
			alias := attributioncorpus.DigestAlias(aliasKey, "E", event)
			// Codex projector uses the byte position at the beginning of the line.
			candidate := nativeCandidate{evidence: store.ScopedID("observation", sourceID, strconv.FormatInt(offset, 10), "message", "user"), logical: nativeAlias(aliasKey, "S", "native_codex_session", session)}
			if active != "" {
				candidate.turn = nativeAlias(aliasKey, "T", "native_codex_turn", session, active)
			}
			result[alias] = candidate
		}
		offset += int64(len(raw))
	}
	if delegated {
		return nil, ErrUnsupported
	}
	return result, nil
}
func hermesCandidates(ctx context.Context, s Source, idKey, aliasKey []byte, native, sourceID string, store *activitystore.Store) (map[string]nativeCandidate, error) {
	if s.NativeSessionID == "" {
		return nil, ErrUnsupported
	}
	db, e := openImmutable(s.SourcePath)
	if e != nil {
		return nil, e
	}
	defer db.Close()
	// The collector owns a copied UID at its earliest physical row, even when
	// that row belongs to another compression session. Scan the sealed source
	// in the same order rather than treating a child's copy as new evidence.
	rows, e := db.QueryContext(ctx, `select id,session_id,timestamp,message_uid,role from messages order by id`)
	if e != nil {
		return nil, ErrUnsupported
	}
	defer rows.Close()
	result := map[string]nativeCandidate{}
	seen := map[string]bool{}
	for rows.Next() {
		var id int64
		var sid, role string
		var stamp float64
		var uid sql.NullString
		if rows.Scan(&id, &sid, &stamp, &uid, &role) != nil {
			return nil, ErrUnsupported
		}
		if id <= 0 || role != "user" {
			continue
		}
		if stamp <= 0 || stamp > 253402300799 || math.IsNaN(stamp) || math.IsInf(stamp, 0) {
			return nil, ErrUnsupported
		}
		whole, fraction := math.Modf(stamp)
		ms := time.Unix(int64(whole), int64(fraction*1e9)).UnixMilli()
		event := attributioncorpus.IdentityEvent(idKey, "hermes", native, "row:"+strconv.FormatInt(id, 10))
		alias := attributioncorpus.DigestAlias(aliasKey, "E", event)
		var obs string
		if uid.String != "" {
			obs = store.ScopedID("observation", sourceID, "uid:"+uid.String, "user", strconv.FormatInt(ms, 10))
		} else {
			obs = store.ScopedID("observation", sourceID, sid, "id:"+strconv.FormatInt(id, 10))
		}
		if uid.String != "" {
			if seen[obs] {
				continue
			}
			seen[obs] = true
		}
		if sid != s.NativeSessionID {
			continue
		}
		if prev := result[alias].evidence; prev != "" && prev != obs {
			return nil, ErrMismatch
		}
		result[alias] = nativeCandidate{evidence: obs}
	}
	if rows.Err() != nil {
		return nil, ErrUnsupported
	}
	return result, nil
}
