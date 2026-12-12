package activitycollect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// CollectHermesDateRange stages 200 records at a time. Reopening a WAL read
// transaction revalidates the staged prefix before reusing it. A change to
// that prefix restarts the window without touching published evidence.
func CollectHermesDateRange(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, start, end time.Time) (Outcome, error) {
	if store == nil || source.Harness != "hermes" || source.Type != "sqlite" || source.Path == "" || start.IsZero() || !start.Before(end) {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid Hermes date source or range")
	}
	id, err := store.SourceID("hermes", "sqlite", source.Path)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid Hermes date source")
	}

	for attempt := 0; attempt < 2; attempt++ {
		out, e := collectHermesWindow(ctx, store, source, id, start, end, attempt == 0)
		if !errors.Is(e, errWindowPrefix) {
			return out, e
		}
	}
	return Outcome{Status: "partial", ErrorCode: "io"}, errWindowPrefix
}

var errWindowPrefix = errors.New("SQLite collection window changed")

func collectHermesWindow(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, id string, start, end time.Time, resume bool) (Outcome, error) {
	old, exists, err := store.Cursor(ctx, id)
	if err != nil {
		return Outcome{Status: "partial", ErrorCode: "io"}, err
	}
	previousStage, staged, err := store.Stage(ctx, id)
	if err != nil {
		return Outcome{Status: "partial", ErrorCode: "io"}, err
	}
	// The source identity here denotes the selected window, not a physical EOF.
	// A later full-history collector must not mistake it for its physical marker.
	scope := HermesWindowIdentity(store, id, start, end)
	if !exists {
		old = activitystore.CursorState{Status: "partial", Fingerprint: store.ScopedID("hermes-date-empty", id), SourceIdentity: scope}
	}

	fingerprint := sha256.New()
	var offset int64
	var expected *activitystore.StagedReplacement
	if staged {
		expected = &previousStage
	}
	resume = resume && staged && previousStage.Base == old && previousStage.Cursor.SourceIdentity == scope && !previousStage.EOF
	restart := true
	save := func(batch activitystore.Batch, final bool) error {
		if !exists {
			if err = store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "hermes", Type: "sqlite", CursorState: old}, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "unknown"}}); err != nil {
				return err
			}
			exists = true
		}
		digest := hex.EncodeToString(fingerprint.Sum(nil))
		if resume && !final && offset <= previousStage.Cursor.Offset {
			if offset == previousStage.Cursor.Offset {
				if previousStage.Cursor.Fingerprint != digest {
					return errWindowPrefix
				}
				resume = false
				restart = false
			}
			return nil
		}
		if resume {
			return errWindowPrefix
		}
		state := activitystore.CursorState{Generation: old.Generation + 1, Status: "partial", Offset: offset, SourceSize: offset, SourceIdentity: scope, Fingerprint: digest}
		batch.Outcome = activitystore.ScanOutcome{Status: "partial", ErrorCount: 0}
		if final {
			state.Status = "complete"
			batch.Outcome = activitystore.ScanOutcome{Status: "complete"}
		}
		batch.Source = activitystore.Source{ID: id, Harness: "hermes", Type: "sqlite", CursorState: state}
		step := activitystore.StageBatch{Base: old, Batch: batch, Expected: expected, EOF: final}
		write := store.AdvanceStage
		if restart {
			write = store.RestartStage
		}
		if e := write(ctx, step); e != nil {
			return e
		}
		next, ok, e := store.Stage(ctx, id)
		if e != nil || !ok || next.Cursor != state || next.Base != old {
			return activitystore.ErrConflict
		}
		expected = &next
		restart = false
		return nil
	}
	probe := exists && !staged && old.Status == "complete" && old.SourceIdentity == scope
	read := func() error {
		return ai.StreamHermesWindow(ctx, source.Path, start, end, false, func(rows []ai.LocalHermesDateMessage, owners []ai.LocalHermesSessionRow) error {
			offset += int64(len(rows) + len(owners))
			batch := activitystore.Batch{}
			seen := make(map[string]bool, len(rows))
			for _, row := range rows {
				if row.ID <= 0 || row.SessionID == "" || row.Timestamp.IsZero() || row.Timestamp.UnixMilli() < start.UnixMilli() || row.Timestamp.UnixMilli() >= end.UnixMilli() {
					return errHermesInvalidMetadata
				}
				role := ""
				switch row.Role {
				case "user", "assistant", "tool":
					role = row.Role
				}
				sid := store.ScopedID("session", "hermes", id, row.SessionID)
				native := "id:" + strconv.FormatInt(row.ID, 10)
				if row.MessageUID != "" {
					native = "uid:" + row.MessageUID
				}
				var oid string
				if row.MessageUID != "" {
					oid = store.ScopedID("observation", id, native, role, strconv.FormatInt(row.Timestamp.UnixMilli(), 10))
				} else {
					oid = store.ScopedID("observation", id, row.SessionID, native)
				}
				if !seen[oid] {
					batch.Observations = append(batch.Observations, activitystore.Observation{ID: oid, SessionID: sid, Kind: "message", Role: role, TimestampMS: row.Timestamp.UnixMilli()})
					seen[oid] = true
				}
				fmt.Fprintf(fingerprint, "m:%d:%s:%s:%s:%d:%s;", row.ID, oid, sid, role, row.Timestamp.UnixMilli(), store.ScopedID("hermes-request", row.ContentDigest, fmt.Sprint(row.DisplayKind, row.CompressedSummary)))
			}
			for _, row := range owners {
				startMS, e := hermesMillis(row.StartedAt)
				if e != nil {
					return e
				}
				endMS, e := hermesMillis(row.EndedAt)
				if e != nil {
					return e
				}
				lastMS, e := hermesMillis(row.LastActivityAt)
				if e != nil {
					return e
				}
				sid := store.ScopedID("session", "hermes", id, row.ID)
				status := "unknown"
				if startMS != nil {
					status = "active"
				}
				if endMS != nil {
					status = "completed"
				}
				if startMS != nil && endMS != nil && *startMS > *endMS {
					status = "conflicting"
				}
				batch.Sessions = append(batch.Sessions, activitystore.Session{ID: sid, StartedMS: startMS, EndedMS: endMS, Status: status})
				if startMS != nil {
					batch.Observations = append(batch.Observations, activitystore.Observation{ID: store.ScopedID("session-start", id, row.ID), SessionID: sid, Kind: "session_start", TimestampMS: *startMS})
				}
				if endMS != nil {
					batch.Observations = append(batch.Observations, activitystore.Observation{ID: store.ScopedID("session-end", id, row.ID), SessionID: sid, Kind: "session_end", TimestampMS: *endMS})
				}
				input, e := hermesCounter(row.InputTokens)
				if e != nil {
					return e
				}
				write, e := hermesCounter(row.CacheWriteTokens)
				if e != nil {
					return e
				}
				read, e := hermesCounter(row.CacheReadTokens)
				if e != nil {
					return e
				}
				output, e := hermesCounter(row.OutputTokens)
				if e != nil {
					return e
				}
				reason, e := hermesCounter(row.ReasoningTokens)
				if e != nil {
					return e
				}
				stamp := int64(0)
				for _, v := range []*int64{lastMS, endMS, startMS} {
					if v != nil {
						stamp = *v
						break
					}
				}
				if input != nil || write != nil || read != nil || output != nil || reason != nil {
					batch.Usage = append(batch.Usage, activitystore.UsageEvent{ID: store.ScopedID("hermes-session-usage", id, row.ID), SessionID: sid, Semantics: "cumulative", ScopeKind: "session", ScopeID: store.ScopedID("hermes-session-scope", id, row.ID), TimestampMS: stamp, InputTokens: input, CacheWriteTokens: write, CachedTokens: read, OutputTokens: output, ReasoningTokens: reason})
				}
				origin := store.ScopedID("hermes-context", row.ParentSessionID.String, row.CWD.String, row.GitRepoRoot.String, row.GitBranch.String, row.CreatedSource.String, row.Title.String)
				fmt.Fprintf(fingerprint, "s:%s:%s:%s:%d:%d:%d;", sid, origin, status, nullableMillis(startMS), nullableMillis(endMS), stamp)
				for _, v := range []*int64{input, write, read, output, reason} {
					if v == nil {
						fmt.Fprint(fingerprint, "n;")
					} else {
						fmt.Fprintf(fingerprint, "%d;", *v)
					}
				}
			}

			if probe {
				return nil
			}
			return save(batch, false)
		})
	}
	if probe {
		if err = read(); err != nil {
			return Outcome{Status: "partial", ErrorCode: failureCode(err)}, err
		}
		if offset == old.Offset && hex.EncodeToString(fingerprint.Sum(nil)) == old.Fingerprint {
			current, found, e := store.Cursor(ctx, id)
			if e != nil || !found || current != old {
				return promotionFailure(activitystore.ErrConflict), activitystore.ErrConflict
			}
			return Outcome{Status: "complete"}, nil
		}
		offset = 0
		fingerprint.Reset()
		probe = false
	}
	err = read()
	if err != nil {
		return Outcome{Status: "partial", ErrorCode: failureCode(err)}, err
	}
	if err = save(activitystore.Batch{}, true); err != nil {
		return promotionFailure(err), err
	}
	stage := *expected
	if old.Generation > 0 && old.SourceIdentity == scope && old.Fingerprint == stage.Cursor.Fingerprint && old.SourceSize == stage.Cursor.SourceSize {
		if err = store.ConfirmUnchangedStage(ctx, stage); err != nil {
			return promotionFailure(err), err
		}
		return Outcome{Status: "complete"}, nil
	}
	observations, usage, err := store.StageCounts(ctx, stage)
	if err == nil {
		err = store.PromoteWindow(ctx, stage, start.UnixMilli(), end.UnixMilli())
	}
	if err != nil {
		return promotionFailure(err), err
	}
	return Outcome{Status: "complete", Observations: observations, UsageEvents: usage}, nil
}

func HermesWindowIdentity(store *activitystore.Store, id string, start, end time.Time) string {
	return store.ScopedID("hermes-window-v2", id, strconv.FormatInt(start.UnixMilli(), 10), strconv.FormatInt(end.UnixMilli(), 10))
}
