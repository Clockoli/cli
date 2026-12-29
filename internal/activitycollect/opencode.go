package activitycollect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"sort"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/agentrecord"
	"github.com/Clockoli/cli/pkg/ai"
)

type openCodeReader func(context.Context, ai.LocalActivitySource) (ai.LocalActivityRead, error)

// CollectOpenCode publishes only complete OpenCode SQLite snapshots. It is not
// wired to the CLI until native SQLite source verification is complete.
func CollectOpenCode(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource) (Outcome, error) {
	return collectOpenCodeWithHooks(ctx, store, source, ai.ReadLocalOpenCodeSQLite, nil)
}

func CollectOpenCodeDateRange(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, start, end time.Time) (Outcome, error) {
	if store == nil || source.Harness != "opencode" || source.Type != "sqlite" || source.Path == "" || start.IsZero() || !start.Before(end) || start.Location() != time.UTC || end.Location() != time.UTC {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid OpenCode window")
	}
	id, e := store.SourceID(source.Harness, source.Type, source.Path)
	if e != nil {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, e
	}
	return collectVerifiedWindow(ctx, store, source, id, start, end, func() (Outcome, error) {
		return collectSQLiteWindow(ctx, store, source, id, start, end, func(h hash.Hash, emit func(activitystore.Batch, int) error) error {
			_, err := ai.ReadLocalOpenCodeWindow(ctx, source, start, end, false, func(records []ai.LocalActivityRecord) error {
				b := activitystore.Batch{}
				if e := projectOpenCode(store, id, records, &b); e != nil {
					return e
				}
				if e := hashOpenCodePage(h, b); e != nil {
					return e
				}
				return emit(b, len(records))
			})
			return err
		})
	})
}

// Hash the same ordered keyed metadata pages for collection and native joins.
func hashOpenCodePage(h hash.Hash, b activitystore.Batch) error {
	enc := json.NewEncoder(h)
	if err := enc.Encode(b.Observations); err != nil {
		return err
	}
	return enc.Encode(b.Usage)
}
func OpenCodeWindowFingerprint(store *activitystore.Store, id string, records []ai.LocalActivityRecord) (string, error) {
	h := sha256.New()
	for len(records) > 0 {
		n := min(200, len(records))
		b := activitystore.Batch{}
		if err := projectOpenCode(store, id, records[:n], &b); err != nil {
			return "", err
		}
		if err := hashOpenCodePage(h, b); err != nil {
			return "", err
		}
		records = records[n:]
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func collectOpenCodeWithHooks(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader openCodeReader, beforeApply func()) (Outcome, error) {
	unavailable := Outcome{Status: "unavailable", ErrorCode: "invalid_data"}
	if store == nil || reader == nil || source.Harness != "opencode" || source.Type != "sqlite" || source.Path == "" {
		return unavailable, errors.New("invalid OpenCode activity source")
	}
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		return unavailable, errors.New("invalid OpenCode activity source")
	}
	for attempt := 0; attempt < 5; attempt++ {
		if ctx.Err() != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, errors.New("OpenCode activity reconciliation cancelled")
		}
		old, exists, e := store.Cursor(ctx, id)
		if e != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, e
		}
		read, readErr := reader(ctx, source)
		if readErr != nil || read.Partial || !read.Reset || !sqliteIdentity(read.Cursor.SourceID) || read.Cursor.Offset != 0 || read.Cursor.PrefixSHA256 != "" || read.Cursor.SourceSize < 0 || !openCodeSQLiteOffsetsValid(read.Records) {
			code := "io"
			if readErr == nil {
				code = "invalid_data"
			}
			if exists {
				if beforeApply != nil {
					beforeApply()
				}
				_, e = markPartial(ctx, store, id, source, old, code)
				if errors.Is(e, activitystore.ErrConflict) {
					continue
				}
				if e != nil {
					return Outcome{Status: "unavailable", ErrorCode: "io"}, e
				}
				return Outcome{Status: "partial", ErrorCode: code}, errors.New("OpenCode SQLite metadata reconciliation failed")
			}
			return Outcome{Status: "unavailable", ErrorCode: code}, errors.New("OpenCode SQLite metadata reconciliation failed")
		}
		b := activitystore.Batch{Source: activitystore.Source{ID: id, Harness: source.Harness, Type: source.Type}, Outcome: activitystore.ScanOutcome{Status: "complete"}}
		if e = projectOpenCode(store, id, read.Records, &b); e != nil {
			if exists {
				if beforeApply != nil {
					beforeApply()
				}
				_, e = markPartial(ctx, store, id, source, old, "invalid_data")
				if errors.Is(e, activitystore.ErrConflict) {
					continue
				}
				if e != nil {
					return Outcome{Status: "unavailable", ErrorCode: "io"}, e
				}
				return Outcome{Status: "partial", ErrorCode: "invalid_data"}, errors.New("OpenCode SQLite metadata reconciliation failed")
			}
			return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("OpenCode SQLite metadata reconciliation failed")
		}
		// Hash only HMAC-normalized evidence. Key the physical main-file
		// identity before persistence; SQLite offsets never become cursors.
		encoded, e := json.Marshal(struct {
			Observations []activitystore.Observation
			Usage        []activitystore.UsageEvent
		}{b.Observations, b.Usage})
		if e != nil {
			return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("OpenCode metadata encoding failed")
		}
		digest := sha256.Sum256(encoded)
		fingerprint := hex.EncodeToString(digest[:])
		next := activitystore.CursorState{Generation: 1, Offset: 0, Fingerprint: fingerprint, Status: "complete", SourceSize: read.Cursor.SourceSize, SourceIdentity: store.ScopedID("opencode-physical-main-file", read.Cursor.SourceID)}
		unchanged := exists && old.Fingerprint == fingerprint && old.SourceIdentity == next.SourceIdentity
		if exists {
			previous := old
			b.Expected = &previous
			next.Generation = old.Generation
			if !unchanged {
				next.Generation++
				b.Replace = true
			}
		}
		b.Source.CursorState = next
		if unchanged {
			b.Sessions = nil
			b.Observations = nil
			b.Turns = nil
			b.Usage = nil
		}
		if beforeApply != nil {
			beforeApply()
		}
		e = store.Apply(ctx, b)
		if errors.Is(e, activitystore.ErrConflict) {
			continue
		}
		if e != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, e
		}
		if unchanged {
			return Outcome{Status: "complete"}, nil
		}
		return Outcome{Status: "complete", Observations: len(b.Observations), UsageEvents: len(b.Usage)}, nil
	}
	return Outcome{Status: "unavailable", ErrorCode: "io"}, activitystore.ErrConflict
}

// OpenCodeMetadataFingerprint is the collector's canonical HMAC-normalized
// metadata projection, shared with the exact native mapping verifier.
func OpenCodeMetadataFingerprint(store *activitystore.Store, sourceID string, records []ai.LocalActivityRecord) (string, error) {
	if store == nil || sourceID == "" {
		return "", errors.New("invalid OpenCode source")
	}
	b := activitystore.Batch{}
	if err := projectOpenCode(store, sourceID, records, &b); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(struct {
		Observations []activitystore.Observation
		Usage        []activitystore.UsageEvent
	}{b.Observations, b.Usage})
	if err != nil {
		return "", err
	}
	fingerprint := sha256.Sum256(encoded)
	return hex.EncodeToString(fingerprint[:]), nil
}

func openCodeSQLiteOffsetsValid(records []ai.LocalActivityRecord) bool {
	for _, record := range records {
		if record.Offset <= 0 {
			return false
		}
	}
	return true
}

func sqliteIdentity(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, ch := range s {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}

func primaryModel(record ai.LocalActivityRecord) string {
	if record.Role == "user" && agentrecord.ValidModel(record.Model) {
		return record.Model
	}
	return ""
}

// OpenCode messages own their token event. Input/cache and output/reasoning
// are separate native counters; no additive total is inferred here.
func projectOpenCode(store *activitystore.Store, sourceID string, records []ai.LocalActivityRecord, b *activitystore.Batch) error {
	sessions := map[string]bool{}
	messages := map[string]bool{}
	turns := map[string]bool{}
	for _, r := range records {
		if r.Kind != "message" || (r.Role != "user" && r.Role != "assistant") || r.SessionID == "" || r.NativeKey == "" || r.Timestamp.IsZero() || r.Offset < 0 || r.Usage != nil && (r.Role != "assistant" || r.Usage.Semantics != "delta") {
			return errors.New("invalid OpenCode metadata")
		}
		sid := store.ScopedID("session", "opencode", r.SessionID)
		key := store.ScopedID("opencode-message", sourceID, r.SessionID, r.NativeKey)
		if messages[key] {
			return errors.New("duplicate OpenCode message")
		}
		messages[key] = true
		// The assistant parentID references the user message, not the preceding
		// wall-clock interval. The source/session join rejects missing parents.
		parent := r.TurnID
		if r.Role == "user" {
			parent = r.NativeKey
		}
		tid := ""
		if parent != "" {
			tid = store.ScopedID("turn", "opencode", r.SessionID, parent)
			if !turns[tid] {
				turns[tid] = true
				b.Turns = append(b.Turns, activitystore.Turn{ID: tid, SessionID: sid, Status: "unknown"})
			}
		}
		sessions[sid] = true
		b.Observations = append(b.Observations, activitystore.Observation{PrimaryModel: primaryModel(r), CompletedMS: r.CompletedMS, ID: store.ScopedID("observation", sourceID, key), SessionID: sid, TurnID: tid, Kind: "message", Role: r.Role, TimestampMS: r.Timestamp.UnixMilli()})
		if u := r.Usage; u != nil {
			for _, counter := range []*int64{u.Input, u.CachedInput, u.CacheWrite, u.Output, u.Reasoning} {
				if counter != nil && *counter < 0 {
					return errors.New("invalid OpenCode counter")
				}
			}
			b.Usage = append(b.Usage, activitystore.UsageEvent{Model: r.Model, NativeTotal: r.NativeTotal, ID: store.ScopedID("usage-message", sourceID, key), SessionID: sid, TurnID: tid, TimestampMS: r.Timestamp.UnixMilli(), Semantics: u.Semantics, ScopeID: store.ScopedID("usage-scope", "opencode", "message", r.SessionID, r.NativeKey), ScopeKind: "message", Ordinal: r.Offset, InputTokens: u.Input, CachedTokens: u.CachedInput, CacheWriteTokens: u.CacheWrite, OutputTokens: u.Output, ReasoningTokens: u.Reasoning})
		}
	}
	for sid := range sessions {
		b.Sessions = append(b.Sessions, activitystore.Session{ID: sid, Status: "unknown"})
	}
	sort.Slice(b.Sessions, func(i, j int) bool { return b.Sessions[i].ID < b.Sessions[j].ID })
	return nil
}
