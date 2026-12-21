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

// A disjoint time entry still advances the single scope revision; existing
// decisions are then hidden by the read join. A selective completion that
// ignores that revision would report zero calls while losing the publication.
func TestUnrelatedTimeEntryHidesPriorPublishedDecision(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	first := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/acme/foo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, first)); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(q) != 1 {
		t.Fatalf("initial time scope: %v %v", q, err)
	}
	task := s.ScopedID("clockoli-time-task", q[0].ScopeID, first.TaskKind, first.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "initial task"}, 0); err != nil {
		t.Fatal(err)
	}
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	d := ReconciliationDecision{ID: s.ScopedID("decision", "unrelated-time"), EvidenceID: batch(source).Observations[0].ID, ContextID: s.ScopedID("context", "unrelated-time"), TaskID: task, CandidateID: s.ScopedID("candidate", "unrelated-time"), CandidateSetID: s.ScopedID("set", "unrelated-time"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: q[0].ScopeID, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "unknown", Outcome: "abstained"}
	if err := s.PublishReconciliationCandidateSet(ctx, ReconciliationCandidateSet{ScopeID: d.ScopeID, EvidenceID: d.EvidenceID, AlgorithmVersion: d.AlgorithmVersion, ModelID: d.ModelID, PromptVersion: d.PromptVersion, CandidateSetID: d.CandidateSetID, ContextID: d.ContextID, SourceID: source, SourceCursor: cursor, ScopeRevision: 1, Decisions: []ReconciliationDecision{d}}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReconciliationDecision(ctx, d); err != nil || !ok {
		t.Fatalf("initial publication missing: %t %v", ok, err)
	}
	second := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1ME", "https://github.com/acme/foo/issues/2", 10000, 11000)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, first, second)); err != nil {
		t.Fatal(err)
	}
	if revision, complete, err := s.TimeScopeRevision(ctx, d.ScopeID); err != nil || !complete || revision != 2 {
		t.Fatalf("unrelated import revision: %d %t %v", revision, complete, err)
	}
	if _, ok, err := s.ReconciliationDecision(ctx, d); err != nil || ok {
		t.Fatalf("stale decision visible after unrelated import: %t %v", ok, err)
	}
}

func TestSourceMatchingFingerprintIncludesTaskAndLexicalIndex(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	cursor, ok, err := s.Cursor(ctx, source)
	if err != nil || !ok {
		t.Fatal("missing source cursor", err)
	}
	first, err := s.SourceMatchingFingerprint(ctx, source, cursor)
	if err != nil {
		t.Fatal(err)
	}
	taskID := s.ScopedID("matching-task", "one")
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: taskID, Text: "first title"}, 0); err != nil {
		t.Fatal(err)
	}
	second, err := s.SourceMatchingFingerprint(ctx, source, cursor)
	if err != nil || second == first {
		t.Fatal("task edit failed to invalidate matching fingerprint", err)
	}
	activityID := s.ScopedID("matching-activity", "one")
	if err := s.ReplaceIndexedActivities(ctx, source, cursor, []IndexedActivity{{ID: activityID, Text: "direct work"}}); err != nil {
		t.Fatal(err)
	}
	third, err := s.SourceMatchingFingerprint(ctx, source, cursor)
	if err != nil || third == second {
		t.Fatal("index edit failed to invalidate matching fingerprint", err)
	}
	if err := s.ReplaceIndexedActivities(ctx, source, cursor, []IndexedActivity{{ID: activityID, Text: "other work"}}); err != nil {
		t.Fatal(err)
	}
	fourth, err := s.SourceMatchingFingerprint(ctx, source, cursor)
	if err != nil || fourth == third {
		t.Fatal("text-only edit failed to invalidate matching fingerprint", err)
	}
}
