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

// CollectHermesDateRange publishes only an exhaustively verified, bounded
// window from one pinned read-only WAL snapshot. Unrelated published history
// remains in the private stage before its atomic promotion.
func CollectHermesDateRange(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, start, end time.Time) (Outcome, error) {
	if store == nil || source.Harness != "hermes" || source.Type != "sqlite" || source.Path == "" || start.IsZero() || !start.Before(end) {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid Hermes date source or range")
	}
	id, err := store.SourceID("hermes", "sqlite", source.Path)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid Hermes date source")
	}
	rows, owners, complete, err := ai.ReadLocalHermesSessionDateRange(ctx, source.Path, start, end)
	if err != nil {
		return Outcome{Status: "partial", ErrorCode: failureCode(err)}, errors.New("Hermes date read incomplete")
	}
	if !complete {
		return Outcome{Status: "partial", ErrorCode: "budget"}, nil
	}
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
	scope := store.ScopedID("hermes-date-scope", id, strconv.FormatInt(start.UnixMilli(), 10), strconv.FormatInt(end.UnixMilli(), 10))
	if !exists {
		old = activitystore.CursorState{Status: "partial", Fingerprint: store.ScopedID("hermes-date-empty", id), SourceIdentity: scope}
		if err = store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "hermes", Type: "sqlite", CursorState: old}, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "unknown"}}); err != nil {
			return Outcome{Status: "partial", ErrorCode: "io"}, err
		}
	}
	fingerprint := sha256.New()
	batch := activitystore.Batch{}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.ID <= 0 || row.SessionID == "" || row.Timestamp.IsZero() || row.Timestamp.UnixMilli() < start.UnixMilli() || row.Timestamp.UnixMilli() >= end.UnixMilli() {
			return Outcome{Status: "partial", ErrorCode: "invalid_data"}, errHermesInvalidMetadata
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
		fmt.Fprintf(fingerprint, "m:%s:%s:%s:%d:%s;", oid, sid, role, row.Timestamp.UnixMilli(), row.ContentDigest)
	}
	for _, row := range owners {
		startMS, e := hermesMillis(row.StartedAt)
		if e != nil {
			return Outcome{Status: "partial", ErrorCode: "invalid_data"}, e
		}
		endMS, e := hermesMillis(row.EndedAt)
		if e != nil {
			return Outcome{Status: "partial", ErrorCode: "invalid_data"}, e
		}
		lastMS, e := hermesMillis(row.LastActivityAt)
		if e != nil {
			return Outcome{Status: "partial", ErrorCode: "invalid_data"}, e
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
			return Outcome{Status: "partial", ErrorCode: "invalid_data"}, e
		}
		write, e := hermesCounter(row.CacheWriteTokens)
		if e != nil {
			return Outcome{Status: "partial", ErrorCode: "invalid_data"}, e
		}
		read, e := hermesCounter(row.CacheReadTokens)
		if e != nil {
			return Outcome{Status: "partial", ErrorCode: "invalid_data"}, e
		}
		output, e := hermesCounter(row.OutputTokens)
		if e != nil {
			return Outcome{Status: "partial", ErrorCode: "invalid_data"}, e
		}
		reason, e := hermesCounter(row.ReasoningTokens)
		if e != nil {
			return Outcome{Status: "partial", ErrorCode: "invalid_data"}, e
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
		fmt.Fprintf(fingerprint, "s:%s:%s:%d:%d:%d;", sid, status, nullableMillis(startMS), nullableMillis(endMS), stamp)
		for _, v := range []*int64{input, write, read, output, reason} {
			if v == nil {
				fmt.Fprint(fingerprint, "n;")
			} else {
				fmt.Fprintf(fingerprint, "%d;", *v)
			}
		}
	}
	contentFingerprint := hex.EncodeToString(fingerprint.Sum(nil))
	if exists && old.Status == "complete" && old.SourceIdentity == scope && old.Fingerprint == contentFingerprint {
		return Outcome{Status: "complete"}, nil
	}
	cursor := activitystore.CursorState{Generation: old.Generation + 1, Status: "complete", SourceIdentity: scope, Fingerprint: contentFingerprint}
	batch.Source = activitystore.Source{ID: id, Harness: "hermes", Type: "sqlite", CursorState: cursor}
	batch.Outcome = activitystore.ScanOutcome{Status: "complete"}
	writeBatch := activitystore.StageBatch{Base: old, Batch: batch, EOF: true}
	if staged {
		writeBatch.Expected = &previousStage
	}
	if err = store.RestartStage(ctx, writeBatch); err != nil {
		return Outcome{Status: "partial", ErrorCode: "io"}, err
	}
	stage, ok, err := store.Stage(ctx, id)
	if err != nil || !ok {
		return Outcome{Status: "partial", ErrorCode: "io"}, errors.New("Hermes date stage unavailable")
	}
	stage, err = store.PreserveHermesDateHistory(ctx, stage, start.UnixMilli(), end.UnixMilli())
	if errors.Is(err, activitystore.ErrHistoryBudget) {
		return Outcome{Status: "partial", ErrorCode: "budget"}, nil
	}
	if err != nil {
		return Outcome{Status: "partial", ErrorCode: "io"}, err
	}
	return promoteWithCounts(ctx, store, stage)
}
