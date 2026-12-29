//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStageSharedParentAndPromotionRollback(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	a.Sessions[0].Status = "completed"
	a.Turns[0].Status = "completed"
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	other, _ := s.SourceID("hermes", "jsonl", filepath.Join(opts.ConfigDir, "other"))
	b := batch(other)
	b.Sessions[0].Status = "aborted"
	b.Turns[0].Status = "aborted"
	b.Observations[0].ID = strings.Repeat("1", 64)
	b.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM turns WHERE id=?`, a.Turns[0].ID).Scan(&status); err != nil || status != "conflicting" {
		t.Fatalf("shared conflict: %q %v", status, err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := Batch{Source: a.Source, Outcome: ScanOutcome{Status: "complete"}}
	next.Source.Generation++
	next.Source.Offset = 120
	next.Source.SourceSize = 120
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	if _, err := s.db.Exec(`CREATE TRIGGER reject_promotion BEFORE UPDATE ON sources WHEN NEW.generation=2 BEGIN SELECT RAISE(FAIL,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.PromoteStage(ctx, stage); err == nil {
		t.Fatal("trigger did not roll back")
	}
	if got, _, _ := s.Cursor(ctx, id); got != base {
		t.Fatalf("published cursor changed: %+v", got)
	}
	if got, ok, _ := s.Stage(ctx, id); !ok || got != stage {
		t.Fatal("stage lost after rollback")
	}
	if got := counts(t, s); got[3] != 2 || got[4] != 2 {
		t.Fatalf("mixed generations: %v", got)
	}
	if _, err := s.db.Exec(`DROP TRIGGER reject_promotion`); err != nil {
		t.Fatal(err)
	}
	if err := s.PromoteStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT status FROM turns WHERE id=?`, a.Turns[0].ID).Scan(&status); err != nil || status != "aborted" {
		t.Fatalf("shared parent not recomputed: %q %v", status, err)
	}
	if got := counts(t, s); got[0] != 2 || got[1] != 1 || got[2] != 1 || got[3] != 1 || got[4] != 1 {
		t.Fatalf("other source lost: %v", got)
	}
}

func TestStageRestartAndMissingInvalidation(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Source.Offset = 8
	next.Source.Status = "partial"
	next.Source.SourceSize = 25
	next.Outcome.Status = "partial"
	next.Observations[0].ID = strings.Repeat("1", 64)
	next.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	fresh := Batch{Source: next.Source, Outcome: ScanOutcome{Status: "complete"}}
	fresh.Source.Offset = 25
	fresh.Source.Status = "complete"
	if err := s.RestartStage(ctx, StageBatch{Expected: &stage, Batch: fresh}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ = s.Stage(ctx, id)
	if err := s.PromoteStage(ctx, stage); err == nil {
		t.Fatal("complete status without EOF promoted")
	}
	if err := s.RestartStage(ctx, StageBatch{Expected: &stage, Batch: fresh, EOF: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.PromoteStage(ctx, stage); !errors.Is(err, ErrConflict) {
		t.Fatalf("old revision promoted: %v", err)
	}
	stage, _, _ = s.Stage(ctx, id)
	if err := s.PromoteStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	if got := counts(t, s); got[1] != 0 || got[2] != 0 || got[3] != 0 || got[4] != 0 {
		t.Fatalf("orphan parents survived: %v", got)
	}
	base, _, _ = s.Cursor(ctx, id)
	fresh.Source.Generation++
	fresh.Source.Offset = 2
	fresh.Source.Status = "partial"
	fresh.Outcome.Status = "partial"
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: fresh}); err != nil {
		t.Fatal(err)
	}
	missing := Batch{Source: fresh.Source, Expected: &base, Outcome: ScanOutcome{Status: "missing"}}
	missing.Source.Generation = base.Generation
	missing.Source.Offset = base.Offset
	missing.Source.Status = "missing"
	if err := s.Apply(ctx, missing); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Stage(ctx, id); err != nil || ok {
		t.Fatalf("missing did not discard: %v %v", ok, err)
	}
}

func TestStageDatabaseRejectsRawMetadata(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	b := batch(id)
	b.Source.Generation++
	b.Source.Status = "partial"
	b.Outcome.Status = "partial"
	b.Observations[0].Role = "secret-prompt"
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: b}); err == nil {
		t.Fatal("raw role accepted")
	}
	b.Observations[0].Role = "assistant"
	b.Usage[0].ScopeID = "native-session-id"
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: b}); err == nil {
		t.Fatal("native scope accepted")
	}
	b.Usage[0].ScopeID = strings.Repeat("7", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: b}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"secret-prompt", "native-session-id", "synthetic-session.jsonl"} {
		if strings.Contains(string(data), raw) {
			t.Fatalf("raw persisted: %s", raw)
		}
	}
}

func TestStagePromotionRejectsForeignObservationAndKeepsReplay(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	other, _ := s.SourceID("hermes", "jsonl", filepath.Join(opts.ConfigDir, "other"))
	b := batch(other)
	b.Observations[0].ID = strings.Repeat("1", 64)
	b.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Source.Offset = 80
	next.Source.SourceSize = 80
	next.Observations[0].ID = b.Observations[0].ID
	next.Usage[0].ID = strings.Repeat("3", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	if observations, usage, err := s.StageCounts(ctx, stage); err != nil || observations != 1 || usage != 1 {
		t.Fatalf("private staged counts: %d %d %v", observations, usage, err)
	}
	if err := s.PromoteStage(ctx, stage); err == nil {
		t.Fatal("foreign observation adopted")
	}
	if got, _, _ := s.Cursor(ctx, id); got != base {
		t.Fatalf("cursor changed: %+v", got)
	}
	if got, ok, _ := s.Stage(ctx, id); !ok || got != stage {
		t.Fatal("replayable stage lost")
	}
	if got := counts(t, s); got[3] != 2 || got[4] != 2 {
		t.Fatalf("mixed generations: %v", got)
	}
}
