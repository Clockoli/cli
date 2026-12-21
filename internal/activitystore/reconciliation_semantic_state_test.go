//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestSemanticStatesSurviveRestartAndSupersession(t *testing.T) {
	s, opts, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/example/project/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) != 1 {
		t.Fatal("missing scope", err)
	}
	scope := queue[0].ScopeID
	task := s.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "Manual task"}, 0); err != nil {
		t.Fatal(err)
	}
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	evidence := b.Observations[0].ID
	state := func(st *Store, contextID string) string {
		v, err := st.ReconciliationSemanticState(ctx, scope, evidence, contextID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := state(s, s.ScopedID("context", "pending")); got != "" {
		t.Fatal("unevaluated state", got)
	}
	for i, want := range []string{"assigned", "unrelated", "unresolved", "awaiting_task", "technical_failure"} {
		contextID := s.ScopedID("context", want)
		set := ReconciliationCandidateSet{ScopeID: scope, EvidenceID: evidence, AlgorithmVersion: "strategy-d", ModelID: "test", PromptVersion: "session-d", ExpectedVersion: int64(i), CandidateSetID: s.ScopedID("set", want), ContextID: contextID, SourceID: source, SourceCursor: cursor, ScopeRevision: 1, SemanticState: want}
		if i < 3 {
			d := ReconciliationDecision{ID: s.ScopedID("decision", want), EvidenceID: evidence, ContextID: contextID, TaskID: task, CandidateID: s.ScopedID("choice", want), CandidateSetID: set.CandidateSetID, ModelID: set.ModelID, PromptVersion: set.PromptVersion, AlgorithmVersion: set.AlgorithmVersion, TaskRevision: 1, ScopeID: scope, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "semantic", Outcome: "abstained", SemanticState: want}
			if want == "assigned" {
				d.Outcome = "linked"
				d.Links = []string{task}
			}
			set.Decisions = []ReconciliationDecision{d}
		}
		if err := s.PublishReconciliationCandidateSet(ctx, set); err != nil {
			t.Fatal(want, err)
		}
		if got := state(s, contextID); got != want {
			t.Fatal(want, got)
		}
		if err := s.PublishReconciliationCandidateSet(ctx, set); err != nil {
			t.Fatal("replay", want, err)
		}
		if i > 0 && state(s, s.ScopedID("context", []string{"assigned", "unrelated", "unresolved", "awaiting_task"}[i-1])) != "" {
			t.Fatal("superseded state remained current")
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := state(reopened, reopened.ScopedID("context", "technical_failure")); got != "technical_failure" {
		t.Fatal("restart", got)
	}
}
