//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"
)

func TestReconciliationInvocationRequiresExactCandidateSetAndUsage(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	a, b := s.ScopedID("task", "a"), s.ScopedID("task", "b")
	for _, id := range []string{a, b} {
		if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: id, Text: "safe task"}, 0); err != nil {
			t.Fatal(err)
		}
	}
	contextID := s.ScopedID("reconciliation", "context")
	abstain := s.ScopedID("reconciliation", "abstain")
	call := AttributionInvocation{ID: s.ScopedID("invocation", "one"), ContextID: contextID, ModelID: "model", PromptVersion: "v1", InputTokens: 7, OutputTokens: 3, Predictions: []AttributionPrediction{
		{ContextID: contextID, CandidateID: a, ModelID: "model", PromptVersion: "v1", TaskRevision: 1, ChoiceID: a},
		{ContextID: contextID, CandidateID: b, ModelID: "model", PromptVersion: "v1", TaskRevision: 1, ChoiceID: abstain},
	}}
	if _, found, err := s.ReconciliationInvocation(ctx, contextID, "model", "v1", call.Predictions); err != nil || found {
		t.Fatalf("premature replay: found=%v err=%v", found, err)
	}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.ReconciliationInvocation(ctx, contextID, "model", "v1", call.Predictions)
	if err != nil || !found || got.ID != call.ID || got.InputTokens != 7 || got.OutputTokens != 3 || len(got.Predictions) != 2 {
		t.Fatalf("exact replay: %+v found=%v err=%v", got, found, err)
	}
	if _, found, err := s.ReconciliationInvocation(ctx, contextID, "model", "v1", call.Predictions[:1]); !errors.Is(err, ErrConflict) || found {
		t.Fatalf("subset replay: found=%v err=%v", found, err)
	}
	changed := append([]AttributionPrediction(nil), call.Predictions...)
	changed[0].TaskRevision++
	if _, found, err := s.ReconciliationInvocation(ctx, contextID, "model", "v1", changed); !errors.Is(err, ErrConflict) || found {
		t.Fatalf("revision replay: found=%v err=%v", found, err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM attribution_predictions WHERE candidate_id=?`, b); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.ReconciliationInvocation(ctx, contextID, "model", "v1", call.Predictions); !errors.Is(err, ErrConflict) || found {
		t.Fatalf("partial replay: found=%v err=%v", found, err)
	}
}
