//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestReconciliationSourceCompletionExpiresAfterTaskContextEdit(t *testing.T) {
	s, _, a := fixture(t)
	ctx := context.Background()
	b := s.ScopedID("source", "second")
	for _, id := range []string{a, b} {
		batch := batch(id)
		if id == b {
			batch.Sessions[0].ID = s.ScopedID("session", "second")
			batch.Turns[0].ID = s.ScopedID("turn", "second")
			batch.Turns[0].SessionID = batch.Sessions[0].ID
			batch.Observations[0].ID = s.ScopedID("observation", "second")
			batch.Observations[0].SessionID = batch.Sessions[0].ID
			batch.Observations[0].TurnID = batch.Turns[0].ID
			batch.Usage[0].ID = s.ScopedID("usage", "second")
			batch.Usage[0].SessionID = batch.Sessions[0].ID
			batch.Usage[0].TurnID = batch.Turns[0].ID
		}
		if err := s.Apply(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/acme/foo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(q) != 1 {
		t.Fatal("missing invalidation")
	}
	task := s.ScopedID("clockoli-time-task", q[0].ScopeID, record.TaskKind, record.TaskID)
	rev, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "initial title"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	cursorA, _, err := s.Cursor(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	cursorB, _, err := s.Cursor(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AckReconciledTimeInvalidations(ctx, q[0].ScopeID, 1, a, cursorA); !errors.Is(err, ErrConflict) {
		t.Fatalf("first source: %v", err)
	}
	if _, err = s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "edited title"}, rev); err != nil {
		t.Fatal(err)
	}
	if err := s.AckReconciledTimeInvalidations(ctx, q[0].ScopeID, 1, b, cursorB); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale source A completion cleared queue: %v", err)
	}
	if pending, err := s.ListTimeInvalidations(ctx, 10); err != nil || len(pending) != 1 {
		t.Fatal("task edit lost invalidation")
	}
	if err := s.AckReconciledTimeInvalidations(ctx, q[0].ScopeID, 1, a, cursorA); err != nil {
		t.Fatalf("after both source completions: %v", err)
	}
}
