//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"github.com/Clockoli/cli/internal/clockolitime"
	"testing"
)

func TestReconciliationCacheSurvivesNoopSourceUpdateButNotTextChange(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/acme/foo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) != 1 {
		t.Fatal("missing scope")
	}
	task := s.ScopedID("clockoli-time-task", queue[0].ScopeID, record.TaskKind, record.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic task"}, 0); err != nil {
		t.Fatal(err)
	}
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	item := IndexedActivity{ID: s.ScopedID("index", "activity"), Text: "synthetic alpha"}
	if err := s.ReplaceIndexedActivities(ctx, source, cursor, []IndexedActivity{item}); err != nil {
		t.Fatal(err)
	}
	d := ReconciliationDecision{ID: s.ScopedID("decision", "stable"), EvidenceID: batch(source).Observations[0].ID, ContextID: s.ScopedID("context", "stable"), TaskID: task, CandidateID: s.ScopedID("candidate", "stable"), CandidateSetID: s.ScopedID("set", "stable"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: queue[0].ScopeID, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "unknown", Outcome: "abstained"}
	if err := s.PublishReconciliationBatch(ctx, queue[0].ScopeID, []ReconciliationDecision{d}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sources SET status=status WHERE source_id=?`, source); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReconciliationDecision(ctx, d); err != nil || !ok {
		t.Fatal("noop source update erased valid decision")
	}
	if err := s.ReplaceIndexedActivities(ctx, source, cursor, []IndexedActivity{item}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReconciliationDecision(ctx, d); err != nil || !ok {
		t.Fatal("identical index erased valid decision")
	}
	item.Text = "synthetic beta"
	if err := s.ReplaceIndexedActivities(ctx, source, cursor, []IndexedActivity{item}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReconciliationDecision(ctx, d); err != nil || ok {
		t.Fatal("text-only source edit retained stale decision")
	}
}
