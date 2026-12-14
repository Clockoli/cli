package activitycollect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

type windowStream func(hash.Hash, func(activitystore.Batch, int) error) error

func collectSQLiteWindow(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, id string, start, end time.Time, stream windowStream) (Outcome, error) {
	for attempt := 0; attempt < 2; attempt++ {
		out, e := stageSQLiteWindow(ctx, store, source, id, start, end, attempt == 0, stream)
		if !errors.Is(e, errWindowPrefix) {
			return out, e
		}
	}
	return Outcome{Status: "partial", ErrorCode: "io"}, errWindowPrefix
}

var errWindowPrefix = errors.New("SQLite collection window changed")

func stageSQLiteWindow(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, id string, start, end time.Time, resume bool, stream windowStream) (Outcome, error) {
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
	scope := SQLiteWindowIdentity(store, source.Harness, id, start, end)
	if !exists {
		old = activitystore.CursorState{Status: "partial", Fingerprint: store.ScopedID(source.Harness+"-date-empty", id), SourceIdentity: scope}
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
			if err = store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: source.Harness, Type: "sqlite", CursorState: old}, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "unknown"}}); err != nil {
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
		batch.Source = activitystore.Source{ID: id, Harness: source.Harness, Type: "sqlite", CursorState: state}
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
	seed := false
	if source.Harness == "hermes" && exists && old.Status == "complete" && old.SourceIdentity == scope {
		seed, err = store.NeedsWindowProofs(ctx, id, start.UnixMilli(), end.UnixMilli())
		if err != nil {
			return promotionFailure(err), err
		}
	}
	probe := !seed && exists && !staged && old.Status == "complete" && old.SourceIdentity == scope
	read := func() error {
		return stream(fingerprint, func(batch activitystore.Batch, n int) error {
			offset += int64(n)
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
	if !seed && old.Generation > 0 && old.SourceIdentity == scope && old.Fingerprint == stage.Cursor.Fingerprint && old.SourceSize == stage.Cursor.SourceSize {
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

func SQLiteWindowIdentity(store *activitystore.Store, harness, id string, start, end time.Time) string {
	return store.ScopedID(harness+"-window-v2", id, strconv.FormatInt(start.UnixMilli(), 10), strconv.FormatInt(end.UnixMilli(), 10))
}
