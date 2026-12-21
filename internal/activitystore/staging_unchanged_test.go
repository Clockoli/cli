//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"
)

func TestConfirmUnchangedStageCASAndRestoresStatus(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	original := batch(id)
	original.Source.SourceIdentity = s.ScopedID("fixture-file")
	if err := s.Apply(ctx, original); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.CursorState = base
	next.Source.Generation++
	next.Source.Status = "complete"
	next.Outcome.Status = "complete"
	start := func(b CursorState) StagedReplacement {
		t.Helper()
		next.Source.CursorState = b
		next.Source.Generation++
		next.Source.Status = "complete"
		if err := s.RestartStage(ctx, StageBatch{Base: b, Batch: next, EOF: true}); err != nil {
			t.Fatal(err)
		}
		stage, ok, err := s.Stage(ctx, id)
		if err != nil || !ok {
			t.Fatalf("stage: %v %v", ok, err)
		}
		return stage
	}
	stage := start(base)
	stale := stage
	if err := s.RestartStage(ctx, StageBatch{Expected: &stage, Base: base, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ = s.Stage(ctx, id)
	if err := s.ConfirmUnchangedStage(ctx, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	if got, ok, _ := s.Stage(ctx, id); !ok || got != stage {
		t.Fatal("stale revision removed stage")
	}
	if err := s.ConfirmUnchangedStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Cursor(ctx, id); got != base {
		t.Fatalf("generation changed: %+v", got)
	}
	if _, ok, _ := s.Stage(ctx, id); ok {
		t.Fatal("stage survived")
	}
	var outcome string
	var generation int64
	if err := s.db.QueryRow(`SELECT status,generation FROM scan_outcomes WHERE source_id=?`, id).Scan(&outcome, &generation); err != nil || outcome != "complete" || generation != base.Generation {
		t.Fatalf("outcome %q %d %v", outcome, generation, err)
	}
	for _, status := range []string{"missing", "partial"} {
		previous := base
		previous.Status = status
		if err := s.Apply(ctx, Batch{Source: Source{ID: id, Harness: "hermes", Type: "jsonl", CursorState: previous}, Expected: &base, Outcome: ScanOutcome{Status: status}}); err != nil {
			t.Fatal(err)
		}
		stage = start(previous)
		if err := s.ConfirmUnchangedStage(ctx, stage); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := s.Cursor(ctx, id); got != base {
			t.Fatalf("status not restored: %+v", got)
		}
	}
	if got := counts(t, s); got[3] != 1 || got[4] != 1 {
		t.Fatalf("published rows changed: %v", got)
	}
	stage = start(base)
	changed := base
	changed.Status = "missing"
	if err := s.Apply(ctx, Batch{Source: Source{ID: id, Harness: "hermes", Type: "jsonl", CursorState: changed}, Expected: &base, Outcome: ScanOutcome{Status: "missing"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmUnchangedStage(ctx, stage); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed base: %v", err)
	}
}

func TestConfirmUnchangedStageRejectsDifferentSnapshotAndIncompleteOldCursor(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	old := batch(id)
	if err := s.Apply(ctx, old); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	for _, mutate := range []func(*CursorState){
		func(c *CursorState) { c.Fingerprint = s.ScopedID("changed") },
		func(c *CursorState) { c.SourceIdentity = s.ScopedID("different-file") },
		func(c *CursorState) { c.SourceSize++; c.Offset++ },
	} {
		candidate := batch(id)
		candidate.Source.CursorState = base
		mutate(&candidate.Source.CursorState)
		candidate.Source.Generation++
		candidate.Source.Status = "complete"
		candidate.Outcome.Status = "complete"
		if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: candidate, EOF: true}); err != nil {
			t.Fatal(err)
		}
		stage, _, _ := s.Stage(ctx, id)
		if err := s.ConfirmUnchangedStage(ctx, stage); !errors.Is(err, ErrConflict) {
			t.Fatalf("different snapshot: %v", err)
		}
		if got, _, _ := s.Cursor(ctx, id); got != base {
			t.Fatalf("changed cursor %+v", got)
		}
		if err := s.DiscardStage(ctx, stage); err != nil {
			t.Fatal(err)
		}
	}
	// A non-EOF published cursor is not an identical completed snapshot, even
	// if its fingerprint and keyed physical identity match the EOF candidate.
	incompleteStore, _, incompleteID := fixture(t)
	partialBatch := batch(incompleteID)
	partialBatch.Source.Offset = 0
	partialBatch.Source.Status = "partial"
	partialBatch.Source.SourceIdentity = incompleteStore.ScopedID("fixture-file")
	partialBatch.Outcome.Status = "partial"
	if err := incompleteStore.Apply(ctx, partialBatch); err != nil {
		t.Fatal(err)
	}
	partial, _, _ := incompleteStore.Cursor(ctx, incompleteID)
	candidate := batch(incompleteID)
	candidate.Source.CursorState = partial
	candidate.Source.Offset = partial.SourceSize
	candidate.Source.Generation++
	candidate.Source.Status = "complete"
	if err := incompleteStore.RestartStage(ctx, StageBatch{Base: partial, Batch: candidate, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := incompleteStore.Stage(ctx, incompleteID)
	if err := incompleteStore.ConfirmUnchangedStage(ctx, stage); !errors.Is(err, ErrConflict) {
		t.Fatalf("incomplete old cursor: %v", err)
	}
	if got, _, _ := incompleteStore.Cursor(ctx, incompleteID); got != partial {
		t.Fatalf("incomplete cursor changed: %+v", got)
	}
}
