//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestPublishReconciliationCandidateSetsRollsBackLaterConflict(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	second := b.Observations[0]
	second.ID = s.ScopedID("evidence", "second")
	b.Observations = append(b.Observations, second)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) == 0 {
		t.Fatalf("scope: %v", err)
	}
	cursor, complete, err := s.Cursor(ctx, source)
	if err != nil || !complete {
		t.Fatalf("cursor: %v", err)
	}
	makeSet := func(id string) ReconciliationCandidateSet {
		return ReconciliationCandidateSet{ScopeID: queue[0].ScopeID, EvidenceID: id, AlgorithmVersion: "v1", ModelID: "test", PromptVersion: "v1", CandidateSetID: s.ScopedID("set", id), ContextID: s.ScopedID("context", id), SourceID: source, SourceCursor: cursor, ScopeRevision: 1}
	}
	first, later := makeSet(b.Observations[0].ID), makeSet(second.ID)
	task := s.ScopedID("clockoli-time-task", first.ScopeID, record.TaskKind, record.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic task"}, 0); err != nil {
		t.Fatal(err)
	}
	first.Decisions = []ReconciliationDecision{{ID: s.ScopedID("decision", "first"), EvidenceID: first.EvidenceID, ContextID: first.ContextID, TaskID: task, CandidateID: s.ScopedID("candidate", "first"), CandidateSetID: first.CandidateSetID, ModelID: first.ModelID, PromptVersion: first.PromptVersion, AlgorithmVersion: first.AlgorithmVersion, TaskRevision: 1, ScopeID: first.ScopeID, ScopeRevision: first.ScopeRevision, SourceID: source, SourceCursor: cursor, Category: "unknown", Outcome: "abstained"}}
	if err := s.PublishReconciliationCandidateSet(ctx, later); err != nil {
		t.Fatal(err)
	}
	stale := later
	stale.CandidateSetID = s.ScopedID("set", "stale")
	if err := s.PublishReconciliationCandidateSets(ctx, []ReconciliationCandidateSet{first, stale}); !errors.Is(err, ErrConflict) {
		t.Fatalf("later stale set: %v", err)
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, first); err != nil || version != 0 {
		t.Fatalf("first set leaked from failed run: version=%d err=%v", version, err)
	}
	if _, found, err := s.ReconciliationDecision(ctx, first.Decisions[0]); err != nil || found {
		t.Fatalf("first decision leaked from failed run: found=%t err=%v", found, err)
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, later); err != nil || version != 1 {
		t.Fatalf("existing later set changed: version=%d err=%v", version, err)
	}
	later.ExpectedVersion = 1
	later.CandidateSetID = s.ScopedID("set", "new")
	if err := s.PublishReconciliationCandidateSets(ctx, []ReconciliationCandidateSet{first, later}); err != nil {
		t.Fatalf("complete run: %v", err)
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, first); err != nil || version != 1 {
		t.Fatalf("first missing: version=%d err=%v", version, err)
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, later); err != nil || version != 2 {
		t.Fatalf("later missing: version=%d err=%v", version, err)
	}
	if _, found, err := s.ReconciliationDecision(ctx, first.Decisions[0]); err != nil || !found {
		t.Fatalf("first decision missing: found=%t err=%v", found, err)
	}
	// A write error in the later set must also roll back replacement rows.
	nextFirst := first
	nextFirst.ExpectedVersion = 1
	nextFirst.CandidateSetID = s.ScopedID("set", "replacement")
	nextFirst.ContextID = s.ScopedID("context", "replacement")
	nextFirst.Decisions = append([]ReconciliationDecision(nil), first.Decisions...)
	nextFirst.Decisions[0].ID = s.ScopedID("decision", "replacement")
	nextFirst.Decisions[0].CandidateSetID = nextFirst.CandidateSetID
	nextFirst.Decisions[0].ContextID = nextFirst.ContextID
	nextLater := later
	nextLater.ExpectedVersion = 2
	nextLater.CandidateSetID = s.ScopedID("set", "later-replacement")
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_later_set BEFORE UPDATE ON reconciliation_publications WHEN OLD.evidence_id='`+later.EvidenceID+`' BEGIN SELECT RAISE(FAIL,'synthetic later failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationCandidateSets(ctx, []ReconciliationCandidateSet{nextFirst, nextLater}); err == nil {
		t.Fatal("later write failure accepted")
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, first); err != nil || version != 1 {
		t.Fatalf("first replacement leaked: version=%d err=%v", version, err)
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, later); err != nil || version != 2 {
		t.Fatalf("later replacement leaked: version=%d err=%v", version, err)
	}
	if _, found, err := s.ReconciliationDecision(ctx, first.Decisions[0]); err != nil || !found {
		t.Fatalf("old decision lost: found=%t err=%v", found, err)
	}
	if _, found, err := s.ReconciliationDecision(ctx, nextFirst.Decisions[0]); err != nil || found {
		t.Fatalf("replacement decision leaked: found=%t err=%v", found, err)
	}
}
