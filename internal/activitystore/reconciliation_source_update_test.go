//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"github.com/Clockoli/cli/internal/clockolitime"
	"testing"
)

func candidateSetForTest(d ReconciliationDecision, expected int64, decisions ...ReconciliationDecision) ReconciliationCandidateSet {
	return ReconciliationCandidateSet{ScopeID: d.ScopeID, EvidenceID: d.EvidenceID, AlgorithmVersion: d.AlgorithmVersion, ModelID: d.ModelID, PromptVersion: d.PromptVersion, ExpectedVersion: expected, CandidateSetID: d.CandidateSetID, ContextID: d.ContextID, SourceID: d.SourceID, SourceCursor: d.SourceCursor, ScopeRevision: d.ScopeRevision, Decisions: decisions}
}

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
	if state, err := s.ReconciliationSemanticState(ctx, d.ScopeID, d.EvidenceID, d.ContextID); err != nil || state != "legacy_unknown" {
		t.Fatalf("historical abstention acquired a fabricated reason: %q %v", state, err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(d, 0, d)); !errors.Is(err, ErrConflict) {
		t.Fatalf("unversioned legacy set silently adopted: %v", err)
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

func TestReconciliationNewContextSupersedesOldLiveDecision(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	a := batch(source)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/acme/foo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) != 1 {
		t.Fatal("missing synthetic scope")
	}
	task := s.ScopedID("clockoli-time-task", queue[0].ScopeID, record.TaskKind, record.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic task"}, 0); err != nil {
		t.Fatal(err)
	}
	cursor, complete, err := s.Cursor(ctx, source)
	if err != nil || !complete {
		t.Fatal("synthetic source incomplete")
	}
	d := ReconciliationDecision{ID: s.ScopedID("decision", "old"), EvidenceID: a.Observations[0].ID, ContextID: s.ScopedID("context", "old-graph"), TaskID: task, CandidateID: s.ScopedID("candidate", "one"), CandidateSetID: s.ScopedID("set", "old-graph"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: queue[0].ScopeID, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "semantic", Outcome: "abstained"}
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(d, 0, d)); err != nil {
		t.Fatal(err)
	}
	newer := d
	newer.ID = s.ScopedID("decision", "new")
	newer.ContextID = s.ScopedID("context", "new-graph")
	newer.CandidateSetID = s.ScopedID("set", "new-graph")
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(newer, 1, newer)); err != nil {
		t.Fatal(err)
	}
	rows, more, err := s.ListReconciliationDecisions(ctx, d.ScopeID, 10)
	if err != nil || more || len(rows) != 1 || rows[0].ID != newer.ID {
		t.Fatalf("old graph context remained visible: rows=%d more=%v err=%v", len(rows), more, err)
	}
}

func TestReconciliationRemovedCandidateIsNotLive(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	a := batch(source)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	first := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/acme/foo/issues/1", 100, 200)
	second := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1ME", "https://github.com/acme/foo/issues/2", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, first, second)); err != nil {
		t.Fatal(err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) == 0 {
		t.Fatal("missing synthetic scope")
	}
	scope := queue[0].ScopeID
	cursor, complete, err := s.Cursor(ctx, source)
	if err != nil || !complete {
		t.Fatal("synthetic source incomplete")
	}
	old := make([]ReconciliationDecision, 0, 2)
	for _, record := range []clockolitime.Record{first, second} {
		task := s.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
		if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic task"}, 0); err != nil {
			t.Fatal(err)
		}
		old = append(old, ReconciliationDecision{ID: s.ScopedID("decision", "old", task), EvidenceID: a.Observations[0].ID, ContextID: s.ScopedID("context", "old"), TaskID: task, CandidateID: s.ScopedID("candidate", task), CandidateSetID: s.ScopedID("set", "both"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: scope, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "semantic", Outcome: "abstained"})
	}
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(old[0], 0, old...)); err != nil {
		t.Fatal(err)
	}
	manualContext := s.ScopedID("manual", scope, old[1].EvidenceID)
	if err := s.SetAttributionCandidateOverride(ctx, manualContext, old[1].CandidateID, old[1].TaskID); err != nil {
		t.Fatal(err)
	}
	mixed := append([]ReconciliationDecision(nil), old...)
	mixed[1].CandidateSetID = s.ScopedID("set", "incorrect-mixed-set")
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(old[0], 1, mixed...)); err == nil {
		t.Fatal("mixed candidate contexts were accepted")
	}
	newer := old[0]
	newer.ID = s.ScopedID("decision", "only-first")
	newer.ContextID = s.ScopedID("context", "new")
	newer.CandidateSetID = s.ScopedID("set", "only-first")
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(newer, 1, newer)); err != nil {
		t.Fatal(err)
	}
	rows, more, err := s.ListReconciliationDecisions(ctx, scope, 10)
	if err != nil || more || len(rows) != 1 || rows[0].ID != newer.ID {
		t.Fatalf("removed candidate remained live: rows=%d more=%v err=%v", len(rows), more, err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(newer, 1, newer)); err != nil {
		t.Fatal("replay failed:", err)
	}
	manual, found, err := s.AttributionDecision(ctx, AttributionPrediction{ContextID: manualContext, CandidateID: old[1].CandidateID, ModelID: "test", PromptVersion: "v1", TaskRevision: 1})
	if err != nil || !found || !manual.Manual || manual.ChoiceID != old[1].TaskID {
		t.Fatal("removed candidate lost its durable manual override")
	}
}
