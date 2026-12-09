package activitycollect

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestReconcileMissingRejectsUnsupportedStoredHermesType(t *testing.T) {
	store, _, source := fixture(t)
	ctx := context.Background()
	id, err := store.SourceID("hermes", "jsonl", filepath.Join(filepath.Dir(source.Path), "unexpected.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(ctx, activitystore.Batch{
		Source:  activitystore.Source{ID: id, Harness: "hermes", Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Status: "complete", Fingerprint: store.ScopedID("synthetic-fingerprint", id)}},
		Outcome: activitystore.ScanOutcome{Status: "complete"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReconcileMissing(ctx, store, "hermes", nil); err == nil {
		t.Fatal("unsupported stored Hermes source silently survived reconciliation")
	}
	cursor, exists, err := store.Cursor(ctx, id)
	if err != nil || !exists || cursor.Status != "complete" {
		t.Fatal("fail-closed reconciliation mutated unsupported stored source")
	}
}
