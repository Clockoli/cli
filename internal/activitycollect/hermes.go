package activitycollect

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

type hermesSnapshotReader func(context.Context, string, func(ai.LocalHermesSnapshotInfo) error, func([]ai.LocalHermesRow) error, func([]ai.LocalHermesSessionRow) error) error

var errHermesInvalidMetadata = errors.New("invalid Hermes metadata")

// CollectHermes uses a store-bound physical EOF marker for unchanged files.
// Any physical change, including an append, takes the pinned full replacement
// path: native ID paging cannot detect edits/deletions of earlier rows or
// session usage updates, so an id>max incremental tail is not safe.
func CollectHermes(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource) (Outcome, error) {
	if store != nil && source.Harness == "hermes" && source.Type == "sqlite" && source.Path != "" {
		id, err := store.SourceID("hermes", "sqlite", source.Path)
		if err == nil {
			old, exists, err := store.Cursor(ctx, id)
			if err != nil {
				return Outcome{Status: "unavailable", ErrorCode: "io"}, err
			}
			if exists && old.Status == "complete" && old.Generation > 0 && old.Offset == old.SourceSize && old.SourceIdentity != "" {
				stamp, ok, err := store.HermesPhysicalMarker(ctx, id, old)
				if err != nil {
					return Outcome{Status: "unavailable", ErrorCode: "io"}, err
				}
				if ok {
					// Stamp is store-keyed. The raw physical stamp is never persisted.
					physical, err := ai.ProbeLocalHermesPhysicalSnapshot(ctx, source.Path)
					if err == nil && physical != "" && store.ScopedID("hermes-physical", physical) == stamp {
						if err := store.ConfirmHermesPhysicalMarker(ctx, id, old, stamp); err == nil {
							return Outcome{Status: "complete"}, nil
						}
					}
					// Unstable or changed files are swept through the ordinary pinned reader.
				}
			}
		}
	}
	return collectHermesWithRetry(ctx, store, source, ai.StreamLocalHermesSnapshotWithInfo)
}

// A live WAL checkpoint can change the main file during a pinned sweep.
// Retry only this typed transient failure from a fresh private stage; never
// publish partial rows or retry malformed metadata and arbitrary I/O errors.
func collectHermesWithRetry(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader hermesSnapshotReader) (Outcome, error) {
	var out Outcome
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		out, err = collectHermesWithHooks(ctx, store, source, reader, nil)
		if !errors.Is(err, ai.ErrLocalHermesSnapshotChanged) || ctx.Err() != nil {
			return out, err
		}
	}
	return out, err
}

// afterPage runs only after a private page commit, for synthetic fault tests.
func collectHermesWithHooks(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader hermesSnapshotReader, afterPage func()) (Outcome, error) {
	unavailable := Outcome{Status: "unavailable", ErrorCode: "invalid_data"}
	if store == nil || reader == nil || source.Harness != "hermes" || source.Type != "sqlite" || source.Path == "" {
		return unavailable, errors.New("invalid Hermes source")
	}
	sourceID, err := store.SourceID("hermes", "sqlite", source.Path)
	if err != nil {
		return unavailable, errors.New("invalid Hermes source")
	}
	old, exists, err := store.Cursor(ctx, sourceID)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "io"}, err
	}
	stage, staged, err := store.Stage(ctx, sourceID)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "io"}, err
	}
	var base activitystore.CursorState
	var identity string
	var physicalStamp string
	var size int64
	var current activitystore.StagedReplacement
	started := false
	fingerprint := sha256.New()
	stageWrite := func(batch activitystore.Batch, eof bool) error {
		write := activitystore.StageBatch{Base: base, Batch: batch, EOF: eof}
		if !started {
			if staged {
				write.Expected = &stage
			}
			err = store.RestartStage(ctx, write)
		} else {
			write.Expected = &current
			err = store.AdvanceStage(ctx, write)
		}
		if err != nil {
			return err
		}
		current, started, err = store.Stage(ctx, sourceID)
		if err != nil {
			return err
		}
		if !started {
			return errors.New("Hermes private stage unavailable")
		}
		if afterPage != nil && !eof {
			afterPage()
		}
		return nil
	}
	makeBatch := func(eof bool) activitystore.Batch {
		status := "partial"
		if eof {
			status = "complete"
		}
		offset := int64(0)
		if eof {
			offset = size
		}
		return activitystore.Batch{Source: activitystore.Source{ID: sourceID, Harness: "hermes", Type: "sqlite", CursorState: activitystore.CursorState{Generation: base.Generation + 1, Offset: offset, SourceSize: size, SourceIdentity: identity, Fingerprint: hex.EncodeToString(fingerprint.Sum(nil)), Status: status}}, Outcome: activitystore.ScanOutcome{Status: status}}
	}
	snapshotErr := reader(ctx, source.Path, func(info ai.LocalHermesSnapshotInfo) error {
		if info.SourceSize < 0 || info.SourceIdentity == "" {
			return errHermesInvalidMetadata
		}
		size = info.SourceSize
		physicalStamp = info.PhysicalStamp
		identity = store.ScopedID("hermes-file", info.SourceIdentity)
		if !exists {
			// A private stage needs a base row; this publishes no evidence. A failed
			// first read is explicitly partial rather than silently complete.
			base = activitystore.CursorState{Generation: 0, Status: "partial", Fingerprint: store.ScopedID("hermes-empty-base", sourceID), SourceIdentity: identity, SourceSize: size}
			if e := store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: sourceID, Harness: "hermes", Type: "sqlite", CursorState: base}, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "unknown"}}); e != nil {
				return e
			}
		} else {
			base = old
		}
		return nil
	}, func(rows []ai.LocalHermesRow) error {
		b := makeBatch(false)
		pageIDs := make(map[string]struct{}, len(rows))
		for _, r := range rows {
			if r.ID <= 0 || r.SessionID == "" || r.Timestamp.IsZero() || r.Timestamp.UnixMilli() < 0 {
				return errHermesInvalidMetadata
			}
			role := ""
			switch r.Role {
			case "user", "assistant", "tool":
				role = r.Role
			}
			// Native roles outside the normalized allowlist remain unknown; never
			// persist arbitrary role text or misclassify them as assistant turns.
			sid := store.ScopedID("session", "hermes", sourceID, r.SessionID)
			native := strconv.FormatInt(r.ID, 10)
			if r.MessageUID != "" {
				native = "uid:" + r.MessageUID
			} else {
				native = "id:" + native
			}
			var id string
			if r.MessageUID != "" {
				// A UID can span compression copies. Only equivalent normalized
				// evidence deduplicates, even when copies cross page boundaries.
				id = store.ScopedID("observation", sourceID, native, role, strconv.FormatInt(r.Timestamp.UnixMilli(), 10))
			} else {
				id = store.ScopedID("observation", sourceID, r.SessionID, native)
			}
			observation := activitystore.Observation{ID: id, SessionID: sid, Kind: "message", Role: role, TimestampMS: r.Timestamp.UnixMilli()}
			if _, ok := pageIDs[id]; !ok {
				pageIDs[id] = struct{}{}
				b.Observations = append(b.Observations, observation)
			}
			// Include the keyed session owner: an otherwise identical message
			// moving between sessions must replace stale published ownership.
			fmt.Fprintf(fingerprint, "m:%s:%s:%s:%d;", id, sid, role, r.Timestamp.UnixMilli())
		}
		b.Source.Fingerprint = hex.EncodeToString(fingerprint.Sum(nil))
		return stageWrite(b, false)
	}, func(rows []ai.LocalHermesSessionRow) error {
		b := makeBatch(false)
		for _, r := range rows {
			if r.ID == "" {
				return errHermesInvalidMetadata
			}
			start, e := hermesMillis(r.StartedAt)
			if e != nil {
				return e
			}
			end, e := hermesMillis(r.EndedAt)
			if e != nil {
				return e
			}
			last, e := hermesMillis(r.LastActivityAt)
			if e != nil {
				return e
			}
			sid := store.ScopedID("session", "hermes", sourceID, r.ID)
			status := "unknown"
			if start != nil {
				status = "active"
			}
			if end != nil {
				status = "completed"
			}
			if start != nil && end != nil && *start > *end {
				status = "conflicting"
			}
			b.Sessions = append(b.Sessions, activitystore.Session{ID: sid, StartedMS: start, EndedMS: end, Status: status})
			if start != nil {
				b.Observations = append(b.Observations, activitystore.Observation{ID: store.ScopedID("session-start", sourceID, r.ID), SessionID: sid, Kind: "session_start", TimestampMS: *start})
			}
			if end != nil {
				b.Observations = append(b.Observations, activitystore.Observation{ID: store.ScopedID("session-end", sourceID, r.ID), SessionID: sid, Kind: "session_end", TimestampMS: *end})
			}
			input, e := hermesCounter(r.InputTokens)
			if e != nil {
				return e
			}
			write, e := hermesCounter(r.CacheWriteTokens)
			if e != nil {
				return e
			}
			read, e := hermesCounter(r.CacheReadTokens)
			if e != nil {
				return e
			}
			output, e := hermesCounter(r.OutputTokens)
			if e != nil {
				return e
			}
			reason, e := hermesCounter(r.ReasoningTokens)
			if e != nil {
				return e
			}
			stamp := int64(0)
			for _, v := range []*int64{last, end, start} {
				if v != nil {
					stamp = *v
					break
				}
			}
			if input != nil || write != nil || read != nil || output != nil || reason != nil {
				b.Usage = append(b.Usage, activitystore.UsageEvent{ID: store.ScopedID("hermes-session-usage", sourceID, r.ID), SessionID: sid, Semantics: "cumulative", ScopeKind: "session", ScopeID: store.ScopedID("hermes-session-scope", sourceID, r.ID), TimestampMS: stamp, InputTokens: input, CacheWriteTokens: write, CachedTokens: read, OutputTokens: output, ReasoningTokens: reason})
			}
			fmt.Fprintf(fingerprint, "s:%s:%s:%d:%d:%d;", sid, status, nullableMillis(start), nullableMillis(end), stamp)
			for _, v := range []*int64{input, write, read, output, reason} {
				if v == nil {
					fmt.Fprint(fingerprint, "n;")
				} else {
					fmt.Fprintf(fingerprint, "%d;", *v)
				}
			}
		}
		b.Source.Fingerprint = hex.EncodeToString(fingerprint.Sum(nil))
		return stageWrite(b, false)
	})
	if snapshotErr != nil {
		if errors.Is(snapshotErr, activitystore.ErrConflict) {
			return Outcome{Status: "partial", ErrorCode: "unknown"}, snapshotErr
		}
		code := "io"
		if errors.Is(snapshotErr, errHermesInvalidMetadata) || errors.Is(snapshotErr, ai.ErrLocalHermesInvalidMetadata) {
			code = "invalid_data"
		}
		if exists || started || base.Fingerprint != "" {
			// This invalidates the interrupted stage and preserves published evidence
			// and its generation/position/identity. Next run must start from scratch.
			previous := old
			if !exists {
				previous = base
			}
			partial := previous
			partial.Status = "partial"
			e := store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: sourceID, Harness: "hermes", Type: "sqlite", CursorState: partial}, Expected: &previous, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: code}})
			if e != nil {
				return Outcome{Status: "partial", ErrorCode: "io"}, e
			}
			if errors.Is(snapshotErr, ai.ErrLocalHermesSnapshotChanged) {
				return Outcome{Status: "partial", ErrorCode: code}, fmt.Errorf("Hermes snapshot failed: %w", ai.ErrLocalHermesSnapshotChanged)
			}
			return Outcome{Status: "partial", ErrorCode: code}, errors.New("Hermes snapshot failed")
		}
		if errors.Is(snapshotErr, ai.ErrLocalHermesSnapshotChanged) {
			return Outcome{Status: "unavailable", ErrorCode: code}, fmt.Errorf("Hermes snapshot unavailable: %w", ai.ErrLocalHermesSnapshotChanged)
		}
		return Outcome{Status: "unavailable", ErrorCode: code}, errors.New("Hermes snapshot unavailable")
	}
	if !started {
		if err = stageWrite(makeBatch(false), false); err != nil {
			return Outcome{Status: "partial", ErrorCode: "io"}, err
		}
	}
	final := makeBatch(true)
	if err = stageWrite(final, true); err != nil {
		if errors.Is(err, activitystore.ErrConflict) {
			return Outcome{Status: "partial", ErrorCode: "unknown"}, err
		}
		return Outcome{Status: "partial", ErrorCode: "io"}, err
	}
	// Only a verified EOF candidate with the same keyed physical file and
	// normalized fingerprint may finish without replacing published evidence.
	// The store repeats this comparison under its stage/base transaction CAS.
	if exists && old.Generation > 0 && old.Offset == old.SourceSize && old.SourceIdentity != "" &&
		current.Cursor.Fingerprint == old.Fingerprint && current.Cursor.SourceIdentity == old.SourceIdentity && current.Cursor.SourceSize == old.SourceSize {
		if err = store.ConfirmUnchangedStage(ctx, current); err != nil {
			if errors.Is(err, activitystore.ErrConflict) {
				return Outcome{Status: "partial", ErrorCode: "unknown"}, err
			}
			return Outcome{Status: "partial", ErrorCode: "io"}, err
		}
		// Physical state is only a cache hint, recorded after the stage CAS.
		recordHermesPhysical(ctx, store, sourceID, source.Path, physicalStamp)
		return Outcome{Status: "complete"}, nil
	}
	out, err := promoteWithCounts(ctx, store, current)
	if err == nil {
		recordHermesPhysical(ctx, store, sourceID, source.Path, physicalStamp)
	}
	return out, err
}

// A changed WAL (including a checkpoint during the sweep) withholds the
// marker. The next invocation falls back to the full pinned replacement.
func recordHermesPhysical(ctx context.Context, store *activitystore.Store, sourceID, path, stamp string) {
	if stamp == "" {
		return
	}
	physical, err := ai.ProbeLocalHermesPhysicalSnapshot(ctx, path)
	if err != nil || physical != stamp {
		return
	}
	cursor, ok, err := store.Cursor(ctx, sourceID)
	if err == nil && ok && cursor.Status == "complete" {
		_ = store.RecordHermesPhysicalMarker(ctx, sourceID, cursor, store.ScopedID("hermes-physical", physical))
	}
}

func hermesMillis(v sql.NullFloat64) (*int64, error) {
	if !v.Valid {
		return nil, nil
	}
	x := v.Float64
	if math.IsNaN(x) || math.IsInf(x, 0) || x <= 0 || x > 253402300799 {
		return nil, errHermesInvalidMetadata
	}
	ms := time.Unix(int64(x), int64((x-math.Trunc(x))*1e9)).UnixMilli()
	if ms <= 0 {
		return nil, errHermesInvalidMetadata
	}
	return &ms, nil
}
func hermesCounter(v sql.NullInt64) (*int64, error) {
	if !v.Valid {
		return nil, nil
	}
	if v.Int64 < 0 {
		return nil, errHermesInvalidMetadata
	}
	n := v.Int64
	return &n, nil
}
func nullableMillis(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
