package activitycollect

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestHermesChangedMainRetriesOnlyFromFreshStage(t *testing.T) {
	s, db, src, _ := hermesFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 257; i++ {
		hermesInsert(t, db, i, "private-session", "")
	}
	if _, err := CollectHermes(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	prior := hermesCursor(t, s, src)
	attempts := 0
	reader := func(ctx context.Context, path string, info func(ai.LocalHermesSnapshotInfo) error, messages func([]ai.LocalHermesRow) error, sessions func([]ai.LocalHermesSessionRow) error) error {
		attempts++
		modified := false
		return ai.StreamLocalHermesSnapshotWithInfo(ctx, path, info, func(rows []ai.LocalHermesRow) error {
			if err := messages(rows); err != nil {
				return err
			}
			if attempts == 1 && !modified {
				modified = true
				changed := time.Now().Add(-time.Duration(attempts) * time.Hour)
				return os.Chtimes(path, changed, changed)
			}
			return nil
		}, sessions)
	}
	out, err := collectHermesWithRetry(context.Background(), s, src, reader)
	if err != nil || out.Status != "complete" || attempts != 2 || summary(t, s).Observations != 257 {
		t.Fatalf("safe retry failed: %+v attempts=%d err=%v", out, attempts, err)
	}
	after := hermesCursor(t, s, src)
	if after.Generation != prior.Generation || after.Status != "complete" {
		t.Fatalf("retry republished identical evidence: %+v %+v", prior, after)
	}
}

func TestHermesChangedMainStopsAfterBoundedRetries(t *testing.T) {
	s, db, src, _ := hermesFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 257; i++ {
		hermesInsert(t, db, i, "private-session", "")
	}
	if _, err := CollectHermes(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	prior := hermesCursor(t, s, src)
	attempts := 0
	reader := func(ctx context.Context, path string, info func(ai.LocalHermesSnapshotInfo) error, messages func([]ai.LocalHermesRow) error, sessions func([]ai.LocalHermesSessionRow) error) error {
		attempts++
		modified := false
		return ai.StreamLocalHermesSnapshotWithInfo(ctx, path, info, func(rows []ai.LocalHermesRow) error {
			if err := messages(rows); err != nil {
				return err
			}
			if !modified {
				modified = true
				changed := time.Now().Add(-time.Duration(attempts) * time.Hour)
				return os.Chtimes(path, changed, changed)
			}
			return nil
		}, sessions)
	}
	out, err := collectHermesWithRetry(context.Background(), s, src, reader)
	if !errors.Is(err, ai.ErrLocalHermesSnapshotChanged) || out.Status != "partial" || out.ErrorCode != "io" || attempts != 2 || summary(t, s).Observations != 257 {
		t.Fatalf("persistent writer claimed complete or lost evidence: %+v attempts=%d err=%v", out, attempts, err)
	}
	after := hermesCursor(t, s, src)
	if after.Generation != prior.Generation || after.Status != "partial" || after.Offset != prior.Offset || after.Fingerprint != prior.Fingerprint {
		t.Fatalf("persistent writer advanced cursor: %+v %+v", prior, after)
	}
}

func TestHermesDoesNotRetryUnrelatedIO(t *testing.T) {
	s, _, src, _ := hermesFixture(t)
	attempts := 0
	reader := func(context.Context, string, func(ai.LocalHermesSnapshotInfo) error, func([]ai.LocalHermesRow) error, func([]ai.LocalHermesSessionRow) error) error {
		attempts++
		return errors.New("synthetic private I/O detail")
	}
	out, err := collectHermesWithRetry(context.Background(), s, src, reader)
	if err == nil || attempts != 1 || out.Status != "unavailable" || out.ErrorCode != "io" {
		t.Fatalf("unrelated error was retried: %+v attempts=%d err=%v", out, attempts, err)
	}
}
