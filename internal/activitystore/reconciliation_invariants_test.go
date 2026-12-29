//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"
)

func TestSemanticCandidateSetLinkInvariants(t *testing.T) {
	s, _, source := fixture(t)
	defer s.Close()
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	scope, evidence := s.ScopedID("scope", "invariants"), batch(source).Observations[0].ID
	set := ReconciliationCandidateSet{
		ScopeID: scope, EvidenceID: evidence, AlgorithmVersion: "strategy-d", ModelID: "test", PromptVersion: "session-d",
		CandidateSetID: s.ScopedID("set", "invariants"), ContextID: s.ScopedID("context", "invariants"),
		SourceID: source, SourceCursor: cursor, ScopeRevision: 1,
	}
	first := ReconciliationDecision{
		ID: s.ScopedID("decision", "first"), EvidenceID: evidence, ContextID: set.ContextID,
		TaskID: s.ScopedID("task", "first"), CandidateID: s.ScopedID("candidate", "first"), CandidateSetID: set.CandidateSetID,
		ModelID: set.ModelID, PromptVersion: set.PromptVersion, AlgorithmVersion: set.AlgorithmVersion,
		TaskRevision: 1, ScopeID: scope, ScopeRevision: 1, SourceID: source, SourceCursor: cursor,
		Category: "semantic", Outcome: "abstained",
	}
	second := first
	second.ID, second.TaskID, second.CandidateID = s.ScopedID("decision", "second"), s.ScopedID("task", "second"), s.ScopedID("candidate", "second")
	for _, state := range []string{"assigned", "unrelated", "unresolved"} {
		set.SemanticState = state
		first.SemanticState, second.SemanticState = state, state
		set.Decisions = []ReconciliationDecision{first, second}
		if state == "assigned" {
			if err := validateReconciliationCandidateSet(set); err == nil {
				t.Fatal("assigned without links accepted")
			}
			first.Outcome, first.Links = "linked", []string{first.TaskID}
			set.Decisions[0] = first
			if err := validateReconciliationCandidateSet(set); err != nil {
				t.Fatal("linked and abstained rejected", err)
			}
			second.Outcome, second.Links = "linked", []string{second.TaskID}
			set.Decisions[1] = second
			if err := validateReconciliationCandidateSet(set); err != nil {
				t.Fatal("multiple valid links rejected", err)
			}
			first.Outcome, first.Links, second.Outcome, second.Links = "abstained", nil, "abstained", nil
		} else {
			if err := validateReconciliationCandidateSet(set); err != nil {
				t.Fatal("valid negative rejected", err)
			}
			first.Outcome, first.Links = "linked", []string{first.TaskID}
			set.Decisions[0] = first
			if err := validateReconciliationCandidateSet(set); err == nil {
				t.Fatal("negative with linked decision accepted")
			}
			first.Outcome, first.Links = "abstained", nil
		}
	}
	for _, state := range []string{"awaiting_task", "technical_failure"} {
		set.SemanticState = state
		set.Decisions = nil
		if err := validateReconciliationCandidateSet(set); err != nil {
			t.Fatal(state, err)
		}
		first.SemanticState = state
		set.Decisions = []ReconciliationDecision{first}
		if err := validateReconciliationCandidateSet(set); err == nil {
			t.Fatal("fabricated inference", state)
		}
	}
}
