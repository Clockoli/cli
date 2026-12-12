//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"
)

func TestNativeWorkRequiresLiveTaskAndIgnoresMatcherUsage(t *testing.T) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	b := batch(source)
	if _, e := s.db.Exec("UPDATE observations SET role='user'; UPDATE usage_events SET semantics='cumulative',input_tokens=50,cached_tokens=20"); e != nil {
		t.Fatal(e)
	}
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	p.Decisions = []ReconciliationDecision{d}
	measured := int64(350)
	x := NativeExecution{Evidence: d.EvidenceID, Operation: s.ScopedID("operation", "one"), Child: b.Sessions[0].ID, Usage: b.Usage[0].ID, DurationMS: &measured, CompletedMS: 1100}
	if e := s.SaveExecutions(ctx, source, 1, map[string]string{d.EvidenceID: b.Sessions[0].ID}, []NativeExecution{x}); e != nil {
		t.Fatal(e)
	}
	report := func() *TaskWorkReport {
		r, e := s.TimeReport(ctx, 900, 1200)
		if e != nil {
			t.Fatal(e)
		}
		return r.AIWork
	}
	if report() != nil {
		t.Fatal("unlinked evidence is not work")
	}
	if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveAttributionInvocation(ctx, AttributionInvocation{ID: s.ScopedID("usage", "matcher"), ContextID: d.ContextID, ModelID: d.ModelID, PromptVersion: d.PromptVersion, InputTokens: 2500, OutputTokens: 7}); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveExecutions(ctx, source, 1, map[string]string{d.EvidenceID: b.Sessions[0].ID}, []NativeExecution{x}); e != nil {
		t.Fatal(e)
	}
	r := report()
	if r == nil || r.Tasks[d.TaskID] == nil || r.Total.Operations != 1 || r.Total.TokenEvents != 1 || r.Total.Timed != 1 || *r.Total.Duration != 350 || *r.Total.Input != 50 || *r.Total.Cached != 20 || *r.Total.Output != 5 || r.Total.Reasoning != nil {
		t.Fatalf("incorrect native work: %+v", r)
	}
	owner := map[string]string{d.EvidenceID: b.Sessions[0].ID}
	if e := s.SaveExecutions(ctx, source, 1, owner, nil); e != nil || report() != nil {
		t.Fatal("disappeared dispatch still counted")
	}
	if e := s.SaveExecutions(ctx, source, 1, owner, []NativeExecution{x}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.db.Exec("UPDATE native_executions SET duration_ms=NULL"); e != nil {
		t.Fatal(e)
	}
	if r = report(); r == nil || r.Total.Duration != nil || r.Total.TokenEvents != 1 {
		t.Fatal("unknown execution time must remain unknown")
	}
	override := s.ScopedID("port-override-v4", d.ScopeID, d.EvidenceID)
	candidate := s.ScopedID("port-candidate-v4", d.EvidenceID, d.TaskID)
	if e := s.SetAttributionCandidateOverride(ctx, override, candidate, s.ScopedID("port-override-abstain-v4", override, candidate)); e != nil {
		t.Fatal(e)
	}
	if report() != nil {
		t.Fatal("manual rejection ignored")
	}
	if e := s.ClearAttributionOverride(ctx, override); e != nil {
		t.Fatal(e)
	}
	for _, q := range []string{"UPDATE reconciliation_publications SET retired=1", "UPDATE reconciliation_publications SET retired=0; UPDATE sources SET generation=2", "UPDATE sources SET generation=1; DELETE FROM time_entries"} {
		if _, e := s.db.Exec(q); e != nil {
			t.Fatal(e)
		}
		if report() != nil {
			t.Fatal("stale attribution counted")
		}
	}
}

func TestNativeCodexWorkOnlyCompletedTurnWithDelta(t *testing.T) {
	ctx := context.Background()
	s, _, _, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	if _, e := s.db.Exec("UPDATE sources SET harness='codex'; UPDATE observations SET role='user'"); e != nil {
		t.Fatal(e)
	}
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	p.Decisions = []ReconciliationDecision{d}
	if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
		t.Fatal(e)
	}
	check := func(timed int) {
		r, e := s.TimeReport(ctx, 0, 2000)
		if e != nil || r.AIWork == nil || r.AIWork.Total.Timed != timed || r.AIWork.Total.TokenEvents != timed {
			t.Fatalf("native turn: %+v %v", r.AIWork, e)
		}
		if timed == 1 && (*r.AIWork.Total.Duration != 1400 || *r.AIWork.Total.Output != 5) {
			t.Fatal("incorrect native duration or counter")
		}
	}
	check(0)
	if _, e := s.db.Exec("UPDATE turns SET status='completed',ended_ms=1500"); e != nil {
		t.Fatal(e)
	}
	check(1)
}
