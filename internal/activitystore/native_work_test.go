//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestNativeWorkRequiresLiveTaskAndIgnoresMatcherUsage(t *testing.T) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	b := batch(source)
	if _, e := s.db.Exec("UPDATE observations SET role='user'; UPDATE usage_events SET semantics='cumulative',input_tokens=50,cached_tokens=20,cache_write_tokens=0"); e != nil {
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
	// A fallback may never replace an already measured runner interval.
	fallback := x
	derived := int64(700)
	fallback.DurationMS = &derived
	fallback.Derived = true
	if e := s.SaveExecutions(ctx, source, 1, map[string]string{d.EvidenceID: b.Sessions[0].ID}, []NativeExecution{fallback}); e != nil {
		t.Fatal(e)
	}
	var kept int64
	if e := s.db.QueryRow("SELECT duration_ms FROM native_executions WHERE derived=0").Scan(&kept); e != nil || kept != measured {
		t.Fatal("lost measured worker", e)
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
	if r.Total.Elapsed == nil || *r.Total.Elapsed != 350 || *r.Total.Tokens != 75 || len(r.Samples) < 1 || r.Samples[len(r.Samples)-1].End != 1100 || *r.Samples[len(r.Samples)-1].Duration != 350 {
		t.Fatal("wrong interval or exclusive cache semantics")
	}
	if samples, e := s.WorkSamples(ctx, s.ScopedID("other", "scope"), 900, 1200); e != nil || len(samples) != 0 {
		t.Fatal("cross-scope sample")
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

func TestNativeOwnedMessageTokensHaveNoInventedDuration(t *testing.T) {
	for _, agent := range []string{"claude", "opencode"} {
		t.Run(agent, func(t *testing.T) {
			ctx := context.Background()
			s, _, _, p, _ := reviewCandidateSetFixture(t)
			d := p.Decisions[0]
			d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
			p.Decisions = []ReconciliationDecision{d}
			if _, err := s.db.Exec("UPDATE sources SET harness=?", agent); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec("UPDATE observations SET role='user'"); err != nil {
				t.Fatal(err)
			}
			sem := "delta"
			if agent == "claude" {
				sem = "cumulative"
			}
			if _, err := s.db.Exec("UPDATE usage_events SET scope_kind='message',semantics=?,input_tokens=4,cached_tokens=8,output_tokens=3", sem); err != nil {
				t.Fatal(err)
			}
			if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
				t.Fatal(e)
			}
			r, e := s.TimeReport(ctx, 0, 2000)
			if e != nil || r.AIWork == nil || r.AIWork.Total.Duration != nil || r.AIWork.Total.TokenEvents != 1 || r.AIWork.Total.Operations != 0 {
				t.Fatalf("message attribution %v %+v", e, r.AIWork)
			}
			if agent == "claude" && *r.AIWork.Total.Tokens != 15 {
				t.Fatal("wrong total")
			}
			if agent == "opencode" && r.AIWork.Total.Tokens != nil {
				t.Fatal("unverified total")
			}
			if _, err := s.db.Exec("UPDATE usage_events SET turn_id=NULL"); err != nil {
				t.Fatal(err)
			}
			r, e = s.TimeReport(ctx, 0, 2000)
			if e != nil || r.AIWork.Total.TokenEvents != 0 {
				t.Fatal("unowned usage")
			}
		})
	}
}
func TestNativeCodexCumulativeNeedsUniqueOwnerAndPriorSnapshot(t *testing.T) {
	ctx := context.Background()
	s, _, _, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	p.Decisions = []ReconciliationDecision{d}
	if _, err := s.db.Exec(`UPDATE sources SET harness='codex';UPDATE observations SET role='user';UPDATE turns SET status='completed',ended_ms=1500;
 UPDATE usage_events SET scope_kind='owner',semantics='cumulative',ordinal=45,input_tokens=40,cached_tokens=30,output_tokens=12,reasoning_tokens=5`); err != nil {
		t.Fatal(err)
	}
	if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
		t.Fatal(e)
	}
	check := func(n int) {
		r, err := s.TimeReport(ctx, 0, 2000)
		if err != nil || r.AIWork == nil || r.AIWork.Total.TokenEvents != n {
			t.Fatalf("unexpected counter coverage %v n=%d %+v", err, n, r.AIWork)
		}
		if n == 1 && (*r.AIWork.Total.Tokens != 44 || *r.AIWork.Total.Reasoning != 3) {
			t.Fatal("bad delta")
		}
	}
	check(0)
	if _, err := s.db.Exec(`INSERT INTO usage_events(id,source_id,session_id,turn_id,timestamp_ms,semantics,input_tokens,cached_tokens,output_tokens,reasoning_tokens,scope_id,scope_kind,ordinal,cache_write_tokens) SELECT ?,source_id,session_id,NULL,99,semantics,10,20,8,2,scope_id,scope_kind,12,NULL FROM usage_events`, s.ScopedID("previous", "sample")); err != nil {
		t.Fatal(err)
	}
	check(1)
	// Desktop compaction can project a different thread snapshot between
	// two ordinary token_count events. It cannot be a delta or a baseline.
	var source string
	if err := s.db.QueryRow("SELECT source_id FROM usage_events LIMIT 1").Scan(&source); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO usage_events(id,source_id,session_id,turn_id,timestamp_ms,semantics,input_tokens,cached_tokens,output_tokens,reasoning_tokens,scope_id,scope_kind,ordinal,cache_write_tokens) SELECT ?,source_id,session_id,turn_id,timestamp_ms,semantics,500,300,40,7,scope_id,scope_kind,20,NULL FROM usage_events WHERE ordinal=45`, s.ScopedID("usage", source, "20", "compacted", "")); err != nil {
		t.Fatal(err)
	}
	check(1)
	if _, err := s.db.Exec("UPDATE usage_events SET input_tokens=1 WHERE ordinal=45"); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestParallelTimeUnion(t *testing.T) {
	a := accumulator(&NativeWork{})
	a.intervals = [][2]int64{{12, 16}, {1, 6}, {3, 8}, {4, 5}, {7, 9}}
	a.finish()
	if *a.metrics.Elapsed != 12 {
		t.Fatal("counted parallel effort twice")
	}
}

func TestSharedNativeWorkHasOneOwnerAndTwoTaskViews(t *testing.T) {
	s, _, _, p, _ := reviewCandidateSetFixture(t)
	ctx := context.Background()
	other := s.ScopedID("task", "second")
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: other, Text: "second task"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO time_entries(id,scope_id,task_id,task_kind_id,url_id,repo_id,issue_id,issue_kind,start_ms,end_ms,source_revision,seen_revision)
 SELECT ?,scope_id,?,task_kind_id,url_id,repo_id,issue_id,issue_kind,200,350,source_revision,seen_revision FROM time_entries`, s.ScopedID("entry", "second"), other); err != nil {
		t.Fatal(err)
	}
	if _, e := s.db.Exec("UPDATE sources SET harness='codex'; UPDATE observations SET role='user'; UPDATE turns SET status='completed',ended_ms=1500"); e != nil {
		t.Fatal(e)
	}
	d := p.Decisions[0]
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID, other}
	p.Decisions = []ReconciliationDecision{d}
	if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
		t.Fatal(e)
	}
	r, e := s.TimeReport(ctx, 0, 2000)
	if e != nil {
		t.Fatal(e)
	}
	a := r.AIWork
	if a == nil || len(a.Tasks) != 2 || a.Total.Shared != 1 || a.Total.SharedUsage != 1 || a.Total.TokenEvents != 1 || *a.Total.Duration != 1400 || *a.Total.Output != 5 || *a.Tasks[other].Human != 150 || *a.Tasks[d.TaskID].Human != 100 {
		t.Fatal("shared task report")
	}
	for _, m := range a.Tasks {
		if m.Shared != 1 || *m.Duration != 1400 || *m.Output != 5 {
			t.Fatal("lost shared reference")
		}
	}
}

func TestInstructionModelV39MigrationPreservesPublishedWork(t *testing.T) {
	for _, tc := range []struct {
		name, model string
	}{
		{name: "v38 without model column"},
		{name: "v38 with existing model column", model: "gpt-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, opts, source, p, _ := reviewCandidateSetFixture(t)
			if _, err := s.db.Exec("UPDATE observations SET role='user'"); err != nil {
				t.Fatal(err)
			}
			d := p.Decisions[0]
			d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
			d.SemanticState, p.SemanticState = "assigned", "assigned"
			p.Decisions = []ReconciliationDecision{d}
			if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
				t.Fatal(err)
			}
			span := InstructionSpan{Evidence: d.EvidenceID, Basis: "derived-parent", Start: 900, End: 1100, Model: tc.model}
			if err := s.SaveInstructionSpans(ctx, source, d.SourceCursor, []InstructionSpan{span}); err != nil {
				t.Fatal(err)
			}
			before, err := s.GitPublicationWork(ctx, p.ScopeID, 2000)
			if err != nil || len(before.Measurements) != 1 {
				t.Fatalf("expected one published measurement before upgrade: %v", err)
			}
			if tc.model == "" {
				if _, err := s.db.Exec("ALTER TABLE instruction_spans DROP COLUMN model"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.db.Exec("PRAGMA user_version=38"); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			upgraded, err := Open(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer upgraded.Close()
			var version int
			if err := upgraded.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
				t.Fatalf("schema version = %d: %v", version, err)
			}
			after, err := upgraded.GitPublicationWork(ctx, p.ScopeID, 2000)
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("published work changed on upgrade: before=%+v after=%+v err=%v", before, after, err)
			}
		})
	}
}

func TestInstructionSpansRequireLivePublication(t *testing.T) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	if _, e := s.db.Exec("UPDATE observations SET role='user'"); e != nil {
		t.Fatal(e)
	}
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	d.SemanticState, p.SemanticState = "assigned", "assigned"
	p.Decisions = []ReconciliationDecision{d}
	if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
		t.Fatal(e)
	}
	cursor, _, _ := s.Cursor(ctx, source)
	span := InstructionSpan{Evidence: d.EvidenceID, Basis: "derived-parent", Start: 900, End: 1100}
	if e := s.SaveInstructionSpans(ctx, source, cursor, []InstructionSpan{span}); e != nil {
		t.Fatal(e)
	}
	before, err := s.GitPublicationWork(ctx, p.ScopeID, 2000)
	if err != nil || len(before.Measurements) != 1 {
		t.Fatal("missing original operation", err)
	}
	revisionBefore, err := s.GitWorkRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	span.Model = "gpt-5"
	if err := s.SaveInstructionSpans(ctx, source, cursor, []InstructionSpan{span}); err != nil {
		t.Fatal(err)
	}
	after, err := s.GitPublicationWork(ctx, p.ScopeID, 2000)
	if err != nil || len(after.Measurements) != len(before.Measurements) {
		t.Fatal("model enrichment changed the operation count", err)
	}
	for k, old := range before.Measurements {
		current := after.Measurements[k]
		if current == nil || current.Model != span.Model || old.Model != "" ||
			current.At != old.At || *current.Duration != *old.Duration || current.Counters != old.Counters {
			t.Fatal("model enrichment changed operation identity or resources")
		}
	}
	if revision, err := s.GitWorkRevision(ctx); err != nil || revision == revisionBefore {
		t.Fatal("model enrichment did not invalidate publication freshness", err)
	}
	for i := 0; i < 2; i++ {
		r, e := s.TimeReport(ctx, 0, 2000)
		if e != nil || r.AIWork == nil || r.AIWork.Total.TokenEvents != 0 || r.AIWork.Total.Derived != 1 || *r.AIWork.Total.Elapsed != 200 {
			t.Fatalf("missing derived interval %v %+v", e, r.AIWork)
		}
		if e := s.SaveInstructionSpans(ctx, source, cursor, []InstructionSpan{span}); e != nil {
			t.Fatal(e)
		}
	}
	if e := s.SaveInstructionSpans(ctx, source, cursor, nil); e != nil {
		t.Fatal(e)
	}
	r, e := s.TimeReport(ctx, 0, 2000)
	if e != nil || r.AIWork == nil || r.AIWork.Total.Duration != nil {
		t.Fatal("stale times after correction")
	}
	cursor.Generation++
	if e := s.SaveInstructionSpans(ctx, source, cursor, []InstructionSpan{span}); e == nil {
		t.Fatal("accepted stale generation")
	}
}

func TestHumanOverlayKeepsUnrelatedScopes(t *testing.T) {
	old := int64(5)
	r := TimeReport{AIWork: &TaskWorkReport{Tasks: map[string]*NativeWork{"task": {Human: &old}, "other": {Human: &old}}}}
	r.ApplyHumanSnapshot(map[string]int64{"task": 15, "unmatched": 33})
	if r.HumanTimeMS != 48 || r.HumanSource != "local_bridge" || len(r.AIWork.Tasks) != 2 || *r.AIWork.Tasks["task"].Human != 15 || *r.AIWork.Tasks["other"].Human != 5 || r.AIWork.Tasks["task"].HumanSource != "local_bridge" {
		t.Fatal("incorrect human snapshot overlay")
	}
}

func TestNoLiveHumanAggregateAcrossScopes(t *testing.T) {
	r := TimeReport{HumanTimeMS: 7, AIWork: &TaskWorkReport{Tasks: map[string]*NativeWork{"a": {}}}}
	r.ApplyHumanSnapshot(map[string]int64{"b": 30})
	if r.HumanTimeMS != 7 || r.HumanSource != "" {
		t.Fatal("unrelated bridge")
	}
	r.ScopeCount = 1
	r.ApplyHumanSnapshot(map[string]int64{"a": 20})
	if r.HumanTimeMS != 7 || r.HumanSource != "" || *r.AIWork.Tasks["a"].Human != 20 {
		t.Fatal("replaced legacy projection")
	}
}

func TestCodexResponseUsageReplacesLegacyStreamOnReplay(t *testing.T) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	if _, e := s.db.Exec("UPDATE sources SET harness='codex'; UPDATE observations SET role='user'; UPDATE turns SET status='completed',ended_ms=1500"); e != nil {
		t.Fatal(e)
	}
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	p.Decisions = []ReconciliationDecision{d}
	if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
		t.Fatal(e)
	}
	c, _, _ := s.Cursor(ctx, source)
	n := int64(3)
	span := InstructionSpan{Evidence: d.EvidenceID, Basis: "native-turn", Start: 100, End: 1500, First: 0, Last: c.Offset - 1, Responses: []CodexResponse{
		{Model: "gpt-5", ID: s.ScopedID("r", "1"), Input: &n, Cached: &n, Output: &n, Reasoning: &n},
		{Model: "gpt-5-mini", ID: s.ScopedID("r", "2"), Input: &n, Cached: &n, Output: &n, Reasoning: &n}}}
	for i := 0; i < 2; i++ {
		if e := s.SaveInstructionSpans(ctx, source, c, []InstructionSpan{span}); e != nil {
			t.Fatal(e)
		}
		r, e := s.TimeReport(ctx, 0, 2000)
		if e != nil || r.AIWork == nil || r.AIWork.Total.TokenEvents != 2 || r.AIWork.Total.Timed != 1 || *r.AIWork.Total.Tokens != 18 || *r.AIWork.Total.Reasoning != 6 {
			t.Fatalf("report: %+v %v", r.AIWork, e)
		}
		for _, m := range []*NativeWork{&r.AIWork.Total, r.AIWork.Tasks[d.TaskID], r.AIWork.Agents["codex"]} {
			if len(m.Models) != 3 || *m.Models["mixed"].Duration != 1400 || *m.Models["gpt-5"].Tokens != 9 || *m.Models["gpt-5-mini"].Tokens != 9 || m.Models["gpt-5"].Duration != nil {
				t.Fatalf("model split %+v", m)
			}
		}
	}
	// One invalid response total must not withhold the instruction,
	// the verified lifecycle, or the independent valid response.
	large := int64(9223372036854775807)
	span.Responses[1].Input = &large
	if e := s.SaveInstructionSpans(ctx, source, c, []InstructionSpan{span}); e != nil {
		t.Fatal(e)
	}
	work, err := s.GitPublicationWork(ctx, p.ScopeID, 2000)
	if err != nil || work.DeferredResources != 1 || len(work.Requests) != 1 || work.Total.Timed != 1 || work.Total.TokenEvents != 1 || *work.Total.Tokens != 9 {
		t.Fatalf("invalid usage blocked independently verified work: %+v %v", work.Total, err)
	}

	span.Dependencies = []string{d.EvidenceID, s.ScopedID("absent", "other")}
	if e := s.SaveInstructionSpans(ctx, source, c, []InstructionSpan{span}); e != nil {
		t.Fatal(e)
	}
	r, err := s.TimeReport(ctx, 0, 2000)
	if err != nil || r.AIWork == nil || r.AIWork.Total.Timed != 0 || r.AIWork.Total.TokenEvents != 0 {
		t.Fatalf("unverified shared operation: %+v %v", r.AIWork, err)
	}
}

func TestCompletedCodexPublicationSurvivesVerifiedAppendOnly(t *testing.T) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	identity := s.ScopedID("id", "file")
	if _, e := s.db.Exec("UPDATE sources SET harness='codex',source_identity=?; UPDATE observations SET role='user'", identity); e != nil {
		t.Fatal(e)
	}
	c, _, _ := s.Cursor(ctx, source)
	d.SourceCursor = c
	p.SourceCursor = c
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	p.Decisions = []ReconciliationDecision{d}
	if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
		t.Fatal(e)
	}
	n := int64(7)
	span := InstructionSpan{Evidence: d.EvidenceID, Basis: "native-turn", Start: 100, End: 1500, First: 0, Last: c.Offset - 1, Responses: []CodexResponse{{ID: s.ScopedID("r", "1"), Input: &n, Cached: ptr(0), Output: &n}}}
	if e := s.SaveInstructionSpans(ctx, source, c, []InstructionSpan{span}); e != nil {
		t.Fatal(e)
	}
	for _, i := range []string{"first", "second", "io-recovery", "unauthenticated"} {
		if i == "io-recovery" {
			interrupted := c
			interrupted.Status = "partial"
			if err := s.Apply(ctx, Batch{Source: Source{ID: source, Harness: "codex", Type: "jsonl", CursorState: interrupted}, Expected: &c, Outcome: ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "io"}}); err != nil {
				t.Fatal(err)
			}
			c = interrupted
		}
		next := c
		next.Status = "complete"
		next.Offset += 50
		next.SourceSize = next.Offset
		next.Fingerprint = s.ScopedID("new", i)
		b := Batch{Source: Source{ID: source, Harness: "codex", Type: "jsonl", CursorState: next}, Expected: &c, Outcome: ScanOutcome{Status: "complete"}}
		apply := s.ApplyVerifiedCodexAppend
		if i == "unauthenticated" {
			apply = s.Apply
		}
		if e := apply(ctx, b); e != nil {
			t.Fatal(e)
		}
		// The normal mapper rebuilds the keyed search index after the
		// source cursor trigger removes it, even on a direct-only wake.
		if e := s.ReplaceIndexedActivities(ctx, source, next, []IndexedActivity{{ID: s.ScopedID("activity", i), Text: "completed development work"}}); e != nil {
			t.Fatal(e)
		}
		r, e := s.TimeReport(ctx, 0, 2000)
		if e != nil {
			t.Fatal(e)
		}
		if i == "unauthenticated" {
			if r.AIWork != nil {
				t.Fatal("unverified cursor survived")
			}
		} else {
			if r.AIWork == nil || r.AIWork.Total.TokenEvents != 1 || r.AIWork.Total.Tokens == nil || *r.AIWork.Total.Tokens != 14 {
				t.Fatal("completed turn lost or duplicated")
			}
			var hash string
			if e := s.db.QueryRow("select source_fingerprint from reconciliation_decisions where id=?", d.ID).Scan(&hash); e != nil || hash != d.SourceCursor.Fingerprint {
				t.Fatal("invocation provenance changed", e)
			}
		}
		c = next
	}
}

func TestWindowCarriesOnlyVerifiedUnchangedMessages(t *testing.T) {
	for _, tc := range []string{"unchanged", "otherWindow", "changed", "deleted", "owner"} {
		t.Run(tc, func(t *testing.T) {
			ctx := context.Background()
			s, _, source, p, _ := reviewCandidateSetFixture(t)
			d := p.Decisions[0]
			stamp := s.ScopedID("request", "first")
			if _, err := s.db.Exec("UPDATE sources SET type='sqlite';UPDATE observations SET role='user',request_digest=?", stamp); err != nil {
				t.Fatal(err)
			}
			d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
			d.SemanticState = "assigned"
			p.Decisions = []ReconciliationDecision{d}
			p.SemanticState, p.Activate = "assigned", true
			if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
				t.Fatal(e)
			}
			c, _, _ := s.Cursor(ctx, source)
			b := batch(source)
			b.Source.Type = "sqlite"
			b.Source.Generation++
			b.Source.Fingerprint = s.ScopedID("window", "more work")
			b.Source.SourceIdentity = s.ScopedID("window", "next")
			b.Observations[0].RequestDigest = stamp
			b.Observations[0].Role = "user"
			lo := int64(0)
			switch tc {
			case "otherWindow":
				lo = 102
				b.Observations = nil
			case "changed":
				b.Observations[0].RequestDigest = s.ScopedID("request", "changed")
			case "deleted":
				b.Observations = nil
			case "owner":
				sid := s.ScopedID("session", "other")
				b.Sessions = append(b.Sessions, Session{ID: sid, StartedMS: ptr(100)})
				b.Observations[0].SessionID = sid
				b.Observations[0].TurnID = ""
			}
			if e := s.RestartStage(ctx, StageBatch{Base: c, Batch: b, EOF: true}); e != nil {
				t.Fatal(e)
			}
			st, ok, e := s.Stage(ctx, source)
			if !ok || e != nil {
				t.Fatal(e)
			}
			if e = s.PromoteWindow(ctx, st, lo, 200); e != nil {
				t.Fatal(e)
			}
			m, e := s.LinkedRequests(ctx, source, b.Source.Generation, 0, 500)
			if e != nil {
				t.Fatal(e)
			}
			if want := tc == "unchanged" || tc == "otherWindow"; (len(m) == 1) != want {
				t.Fatalf("links %d want linked=%t", len(m), want)
			}
			var active int
			if e := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_active_engines WHERE scope_id=? AND evidence_id=?`, p.ScopeID, p.EvidenceID).Scan(&active); e != nil {
				t.Fatal(e)
			}
			if want := tc == "unchanged" || tc == "otherWindow"; (active == 1) != want {
				t.Fatalf("active engine %d want preserved=%t", active, want)
			}
		})
	}
}

func TestWindowExtendsVerifiedWorkerResourcesWithoutReplacingParent(t *testing.T) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	b := batch(source)
	d := p.Decisions[0]
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	p.Decisions = []ReconciliationDecision{d}
	proof := s.ScopedID("request", "same parent")
	if _, err := s.db.Exec("UPDATE sources SET type='sqlite'; UPDATE observations SET role='user',request_digest=?; UPDATE usage_events SET semantics='cumulative',input_tokens=50,cached_tokens=20,cache_write_tokens=0", proof); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	other := p
	other.ContextID = s.ScopedID("other", "context")
	if _, _, ok := s.ReplayOwner(ctx, other); ok {
		t.Fatal("different context could eclipse current owner")
	}
	first := NativeExecution{Evidence: d.EvidenceID, Operation: s.ScopedID("op", "A"), Child: b.Sessions[0].ID, Usage: b.Usage[0].ID, DurationMS: ptr(350), CompletedMS: 1100}
	req := map[string]string{d.EvidenceID: b.Sessions[0].ID}
	if err := s.SaveExecutions(ctx, source, 1, req, []NativeExecution{first}); err != nil {
		t.Fatal(err)
	}
	c, _, _ := s.Cursor(ctx, source)
	b.Source.Type = "sqlite"
	b.Source.Generation++
	b.Source.Fingerprint = s.ScopedID("window", "new worker")
	b.Source.SourceIdentity = s.ScopedID("window", "new cursor")
	b.Observations[0].Role, b.Observations[0].RequestDigest = "user", proof
	u := &b.Usage[0]
	u.Semantics, u.InputTokens, u.CachedTokens, u.CacheWriteTokens = "cumulative", ptr(50), ptr(20), ptr(0)
	next := *u
	next.ID, next.SessionID, next.ScopeID, next.TurnID = s.ScopedID("usage", "B"), s.ScopedID("session", "B"), s.ScopedID("scope", "B"), ""
	b.Sessions = append(b.Sessions, Session{ID: next.SessionID, StartedMS: ptr(100)})
	b.Usage = append(b.Usage, next)
	if e := s.RestartStage(ctx, StageBatch{Base: c, Batch: b, EOF: true}); e != nil {
		t.Fatal(e)
	}
	st, ok, e := s.Stage(ctx, source)
	if !ok || e != nil {
		t.Fatal(e)
	}
	if e = s.PromoteWindow(ctx, st, 0, 1200); e != nil {
		t.Fatal(e)
	}
	second := NativeExecution{Evidence: d.EvidenceID, Operation: s.ScopedID("op", "B"), Child: next.SessionID, Usage: next.ID, DurationMS: ptr(100), CompletedMS: 1150}
	first.DurationMS = nil
	for i := 0; i < 2; i++ {
		if e = s.SaveExecutions(ctx, source, 2, req, []NativeExecution{first, second}); e != nil {
			t.Fatal(e)
		}
		r, e := s.TimeReport(ctx, 900, 1200)
		if e != nil || r.AIWork == nil {
			t.Fatal("parent lost", e)
		}
		v := r.AIWork.Total
		if v.Operations != 2 || v.TokenEvents != 2 || v.Duration == nil || *v.Duration != 450 || v.Elapsed == nil || *v.Elapsed != 400 || v.Tokens == nil || *v.Tokens != 150 {
			t.Fatalf("lost or duplicated resources %+v", v)
		}
	}
	work, err := s.GitPublicationWork(ctx, p.ScopeID, 1200)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range [][2]string{{"operation", first.Operation}, {"usage", first.Usage}, {"operation", second.Operation}, {"usage", second.Usage}} {
		m := work.Measurements[key]
		if m == nil || m.Basis != "derived-worker" {
			t.Fatalf("worker provenance missing from %v: %+v", key, m)
		}
	}

}

func TestMessageExecutionNeedsFinalAndStopsAtAnotherUser(t *testing.T) {
	for _, agent := range []string{"claude", "opencode"} {
		t.Run(agent, func(t *testing.T) {
			ctx := context.Background()
			s, _, source, p, _ := reviewCandidateSetFixture(t)
			b := batch(source)
			d := p.Decisions[0]
			d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
			p.Decisions = []ReconciliationDecision{d}
			exec := func(q string, args ...any) {
				if _, e := s.db.Exec(q, args...); e != nil {
					t.Fatal(e)
				}
			}
			exec("UPDATE sources SET harness=?", agent)
			exec("UPDATE observations SET role='user'")
			root, sid := b.Turns[0].ID, b.Sessions[0].ID
			edge := root
			sem, model := "delta", "gpt-5"
			if agent == "claude" {
				sem, model = "cumulative", "claude-opus-4"
				metadata := s.ScopedID("uuid", "metadata")
				exec("INSERT INTO turns(id,session_id,status) VALUES(?,?,'unknown')", metadata, sid)
				exec("INSERT INTO observations(id,source_id,session_id,turn_id,kind,role,timestamp_ms,node_id) VALUES(?,?,?,?,'lineage','',100,?)", s.ScopedID("metadata", "1"), source, sid, root, metadata)
				first := s.ScopedID("uuid", "first")
				edge = s.ScopedID("uuid", "tool")
				exec("INSERT INTO turns(id,session_id,status) VALUES(?,?,'unknown'),(?,?,'unknown')", first, sid, edge, sid)
				exec("INSERT INTO observations(id,source_id,session_id,turn_id,kind,role,timestamp_ms,node_id) VALUES(?,?,?,?,'message','assistant',201,?),(?,?,?,?,'message','tool',211,?)", s.ScopedID("assistant", "1"), source, sid, metadata, first, s.ScopedID("tool", "1"), source, sid, first, edge)
			}
			exec("UPDATE usage_events SET turn_id=?,timestamp_ms=300,scope_kind='message',semantics=?,model=?,input_tokens=4,cached_tokens=2,cache_write_tokens=1,output_tokens=3,reasoning_tokens=2,native_total=12", edge, sem, model)
			final := s.ScopedID("assistant", "final")
			exec("INSERT INTO observations(id,source_id,session_id,turn_id,kind,role,timestamp_ms) VALUES(?,?,?,?,'message','assistant',300)", final, source, sid, edge)
			if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
				t.Fatal(err)
			}
			work := func() *NativeWork {
				r, e := s.TimeReport(ctx, 0, 2000)
				if e != nil || r.AIWork == nil {
					t.Fatalf("report %v %+v", e, r.AIWork)
				}
				return &r.AIWork.Total
			}
			m := work()
			if m.Duration != nil || m.Unknown != 1 || m.TokenEvents != 1 {
				t.Fatalf("running %+v", m)
			}
			exec("UPDATE observations SET completed_ms=401 WHERE id=?", final)
			for i := 0; i < 2; i++ {
				m = work()
				if m.Duration == nil || *m.Duration != 300 || m.Timed != 1 || m.Derived != 1 || m.TokenEvents != 1 || *m.Models[model].Duration != 300 {
					t.Fatalf("interval %+v", m)
				}
				if agent == "claude" && *m.Tokens != 9 || agent == "opencode" && (*m.Tokens != 12 || *m.Output != 5) {
					t.Fatalf("categories %+v", m)
				}
			}
			if agent == "claude" {
				old := s.ScopedID("old", "location")
				exec("insert into sources select ?,harness,type,generation,offset,fingerprint,'missing',source_size,source_identity from sources where source_id=?", old, source)
				exec("insert into observations(id,source_id,session_id,turn_id,kind,role,timestamp_ms) values(?,?,?,?,'message','user',101)", s.ScopedID("old", "request"), old, sid, root)
				exec(`insert into usage_events (id,source_id,session_id,turn_id,timestamp_ms,semantics,input_tokens,cached_tokens,output_tokens,scope_id,scope_kind,ordinal,cache_write_tokens,model,native_total)
 select ?,?,session_id,turn_id,timestamp_ms,semantics,input_tokens,cached_tokens,output_tokens,scope_id,scope_kind,ordinal,cache_write_tokens,model,native_total from usage_events where source_id=?`, s.ScopedID("old", "usage"), old, source)
				if m = work(); m.Duration == nil || *m.Duration != 300 || m.TokenEvents != 1 || *m.Tokens != 9 {
					t.Fatal("missing copy blocked live usage")
				}
				exec("update usage_events set output_tokens=4 where source_id=?", old)
				if m = work(); m.TokenEvents != 0 {
					t.Fatal("conflicting shadow charged")
				}
				exec("update usage_events set output_tokens=3 where source_id=?", old)
				exec("update sources set status='complete' where source_id=?", old)
				if m = work(); m.TokenEvents != 0 || m.Duration != nil {
					t.Fatal("live duplicate charged")
				}
				exec("update sources set status='missing' where source_id=?", old)
			}
			if agent == "opencode" {
				exec("UPDATE usage_events SET native_total=10")
				if m = work(); *m.Tokens != 10 || *m.Output != 3 {
					t.Fatal("inclusive reasoning")
				}
				exec("UPDATE usage_events SET native_total=19")
				if m = work(); m.Tokens != nil || m.TokenEvents != 1 {
					t.Fatal("ambiguous total")
				}
			}
			exec("INSERT INTO observations(id,source_id,session_id,kind,role,timestamp_ms) VALUES(?,?,?,'message','user',255)", s.ScopedID("user", "switch"), source, sid)
			if m = work(); m.Duration != nil || m.TokenEvents != 0 {
				t.Fatalf("crossed next instruction %+v", m)
			}
		})
	}
}

func TestParentCounterProofRequiresExactSnapshot(t *testing.T) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	if _, err := s.db.Exec("UPDATE observations SET role='user';UPDATE usage_events SET semantics='cumulative',input_tokens=8,cached_tokens=9,cache_write_tokens=4,output_tokens=7,reasoning_tokens=1"); err != nil {
		t.Fatal(err)
	}
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	p.Decisions = []ReconciliationDecision{d}
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	proof := &HermesProof{Model: "gpt-5", Counters: [5]int64{8, 9, 4, 7, 1}}
	spans := []InstructionSpan{{Evidence: d.EvidenceID, Start: 101, End: 200, Basis: "derived-parent"}, {Evidence: d.EvidenceID, Start: 500, End: 600, Basis: "derived-parent", Proof: proof}}
	c, _, _ := s.Cursor(ctx, source)
	for i := 0; i < 3; i++ {
		if i == 2 {
			proof.Counters[1]++
		}
		if e := s.SaveWindowSpans(ctx, source, c, spans, map[string]string{d.EvidenceID: batch(source).Sessions[0].ID}); e != nil {
			t.Fatal(e)
		}
		r, e := s.TimeReport(ctx, 0, 1000)
		if e != nil || r.AIWork == nil {
			t.Fatalf("%v", e)
		}
		m := r.AIWork.Total
		if i == 2 {
			if m.TokenEvents != 0 || m.UnallocatedParents != 1 {
				t.Fatalf("changed counters %+v", m)
			}
		} else if m.TokenEvents != 1 || *m.Tokens != 28 || m.UnallocatedParents != 0 || *m.Duration != 199 {
			t.Fatalf("duplicate usage %+v", m)
		}
	}
	if modelName("/Users/name/model") != "" || modelName("user@host") != "" || modelName("vendor/custom-model-v7") != "vendor/custom-model-v7" || modelName("anthropic/claude-sonnet-4") != "anthropic/claude-sonnet-4" {
		t.Fatal("model label privacy")
	}
}

func TestHermesSessionOnlyUsage(t *testing.T) {
	for _, mode := range []string{"exclusive", "snapshot", "anchor", "mixed", "compressed", "lost-span", "shared", "allocated", "worker", "missing", "changed", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, _, source, p, _ := reviewCandidateSetFixture(t)
			d := p.Decisions[0]
			sid := batch(source).Sessions[0].ID
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := s.db.Exec(q, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec("UPDATE observations SET role='user';UPDATE usage_events SET semantics='cumulative',input_tokens=8,cached_tokens=9,cache_write_tokens=4,output_tokens=7,reasoning_tokens=1")
			d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
			if mode == "shared" {
				other := s.ScopedID("task", "second")
				if _, e := s.UpsertAttributionTask(ctx, AttributionTask{ID: other, Text: "second task"}, 0); e != nil {
					t.Fatal(e)
				}
				exec(`INSERT INTO time_entries(id,scope_id,task_id,task_kind_id,url_id,repo_id,issue_id,issue_kind,start_ms,end_ms,source_revision,seen_revision)
 SELECT ?,scope_id,?,task_kind_id,url_id,repo_id,issue_id,issue_kind,200,350,source_revision,seen_revision FROM time_entries`, s.ScopedID("entry", "second"), other)
				d.Links = append(d.Links, other)
			}
			p.Decisions = []ReconciliationDecision{d}
			if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
				t.Fatal(e)
			}
			proof := &HermesProof{Model: "gpt-6-sol", Counters: [5]int64{8, 9, 4, 7, 1}}
			v := HermesSessionProof{Session: sid, ClosedMS: 800, Evidence: []string{d.EvidenceID}, Proof: proof}
			if mode == "snapshot" || mode == "anchor" || mode == "mixed" {
				v.ClosedMS = 0
				v.SnapshotMS = 800
			}
			if mode == "anchor" {
				v.AnchorTotal, v.AnchorOutput = 12, 3
			}
			if mode == "mixed" {
				proof.Model = ""
				proof.ByModel = map[string][5]int64{"gpt-6-sol": {3, 2, 1, 2, 1}, "gpt-6.2-sol": {5, 7, 3, 5, 0}}
			}
			links := map[string]string{d.EvidenceID: sid}
			if mode == "compressed" || mode == "lost-span" {
				other := s.ScopedID("physical", "handoff")
				exec("INSERT INTO sessions VALUES(?,100,800,'completed')", other)
				exec("INSERT INTO source_sessions VALUES(?,?,100,800,'completed')", source, other)
				exec("UPDATE usage_events SET session_id=?,scope_id=?,turn_id=NULL", other, other)
				v.Session = other
				v.CompressionOnly = true
			}
			if mode == "missing" {
				ev := s.ScopedID("prior", "missing")
				v.Evidence = append(v.Evidence, ev)
				links[ev] = s.ScopedID("prior", "session")
			}
			span := InstructionSpan{Evidence: d.EvidenceID, Start: 101, End: 200, Basis: "derived-parent"}
			if mode == "mixed" {
				span.Model = "gpt-6-sol"
			}
			if mode == "allocated" {
				span.Proof = proof
			}
			if mode == "worker" {
				op := NativeExecution{Evidence: d.EvidenceID, Operation: s.ScopedID("worker", "one"), Child: sid, Usage: batch(source).Usage[0].ID, CompletedMS: 650}
				if e := s.SaveExecutions(ctx, source, 1, links, []NativeExecution{op}); e != nil {
					t.Fatal(e)
				}
			}
			c, _, _ := s.Cursor(ctx, source)
			for i := 0; i < 2; i++ {
				if e := s.SaveWindowSpans(ctx, source, c, []InstructionSpan{span}, links, v); e != nil {
					t.Fatal(e)
				}
				span.Model = "" // A later resource pass may no longer have the rotated log.
			}
			if mode == "lost-span" {
				exec("DELETE FROM instruction_spans")
			}
			if mode == "changed" {
				exec("UPDATE usage_events SET input_tokens=input_tokens+1")
			}
			if mode == "revoked" {
				exec("UPDATE reconciliation_publications SET retired=1")
			}
			report := func(lo, hi int64) *TaskWorkReport {
				r, e := s.TimeReport(ctx, lo, hi)
				if e != nil {
					t.Fatal(e)
				}
				return r.AIWork
			}
			a := report(0, 1000)
			b := report(800, 1000)
			if mode == "mixed" {
				if b == nil || b.Total.TokenEvents != 1 || b.Total.SessionUsage != 1 || *b.Total.Tokens != 28 || b.Total.Duration != nil ||
					len(b.Total.Models) != 2 || *b.Total.Models["gpt-6-sol"].Tokens != 8 || *b.Total.Models["gpt-6.2-sol"].Tokens != 20 ||
					*a.Total.Duration != 99 || a.Total.Requests != 1 || *a.Total.Models["gpt-6-sol"].Duration != 99 {
					t.Fatalf("mixed session accounting: %+v", b)
				}
				work, err := s.GitPublicationWork(ctx, p.ScopeID, 1000)
				if err != nil || len(work.Measurements) != 3 {
					t.Fatalf("published measurements: %v %v", work.Measurements, err)
				}
				var parts int
				for _, row := range work.Measurements {
					if row.Kind == "session_usage" && row.SessionGroup != "" {
						parts++
					}
				}
				if parts != 1 {
					t.Fatal("model slices did not preserve their session identity")
				}
				return
			}
			if mode == "compressed" {
				if b == nil || b.Total.SessionUsage != 1 || b.Total.TokenEvents != 1 || *b.Total.Tokens != 28 || b.Total.Duration != nil {
					t.Fatal("physical usage or window mismatch")
				}
				return
			}
			if mode == "anchor" {
				total := b.Total
				if total.TokenEvents != 1 || total.Tokens == nil || *total.Tokens != 12 ||
					total.Output == nil || *total.Output != 3 || total.Input != nil ||
					total.Cached != nil || total.Duration != nil || *a.Total.Duration != 99 {
					t.Fatalf("response anchor must preserve partial usage and time independently: %+v", total)
				}
				work, err := s.GitPublicationWork(ctx, p.ScopeID, 1000)
				if err != nil || !work.Requests[d.EvidenceID].ParentUsagePending || len(work.Measurements) != 2 {
					t.Fatalf("partial response cleared the outstanding parent bill: %+v %v", work, err)
				}
				before := work.Measurements[[2]string{"session_usage", batch(source).Usage[0].ID}]
				v.AnchorTotal, v.AnchorOutput = 0, 0
				if err := s.RefreshHermesSessionUsage(ctx, source, c, links, v); err != nil {
					t.Fatal(err)
				}
				full := report(800, 1000).Total
				after, err := s.GitPublicationWork(ctx, p.ScopeID, 1000)
				if err != nil || full.Tokens == nil || *full.Tokens != 28 ||
					after.Requests[d.EvidenceID].ParentUsagePending || before == nil ||
					after.Measurements[[2]string{"session_usage", batch(source).Usage[0].ID}] == nil {
					t.Fatalf("full proof should replace the anchor with the same identity: %+v %v", full, err)
				}
				return
			}
			if mode == "snapshot" {
				if b == nil || b.Total.TokenEvents != 1 || *b.Total.Tokens != 28 || b.Total.Duration != nil || b.Samples[0].Basis != "hermes-session-snapshot" {
					t.Fatal("provisional ownership")
				}
				exec("UPDATE usage_events SET output_tokens=output_tokens+1")
				if report(800, 1000) != nil {
					t.Fatal("mutated counter retained snapshot")
				}
				return
			}
			if mode != "exclusive" {
				if b != nil {
					t.Fatalf("unexpected close charge %+v", b)
				}
				if mode == "revoked" {
					if a != nil {
						t.Fatal("revoked")
					}
					return
				}
				if mode == "allocated" || mode == "worker" {
					if a.Total.TokenEvents != 1 || *a.Total.Tokens != 28 {
						t.Fatal("duplicate")
					}
				} else if a.Total.TokenEvents != 0 || a.Total.UnknownSessions != 1 {
					t.Fatalf("ambiguous %+v", a.Total)
				}
				return
			}
			if b == nil || b.Total.Requests != 0 || b.Total.Operations != 0 || b.Total.Unknown != 0 || b.Total.Duration != nil || b.Total.Elapsed != nil || len(b.Samples) != 1 || b.Samples[0].Basis != "hermes-session" || b.Samples[0].Request != 0 {
				t.Fatal("fabricated interval or request")
			}
			if report(0, 800).Total.TokenEvents != 0 || a.Total.Requests != 1 || a.Total.UnallocatedParents != 1 || *a.Total.Duration != 99 {
				t.Fatal("window or allocation")
			}
			for _, m := range []*NativeWork{&a.Total, a.Agents["hermes"], a.Tasks[d.TaskID], &b.Total} {
				if m.SessionUsage != 1 || m.TokenEvents != 1 || *m.Tokens != 28 || *m.Models["gpt-6-sol"].Tokens != 28 || m.UnknownSessions != 0 {
					t.Fatalf("session metrics %+v", m)
				}
			}
		})
	}
}

func TestCompletedCodexLinkWithoutAllocation(t *testing.T) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	identity := s.ScopedID("id", "file")
	if _, e := s.db.Exec("UPDATE sources SET harness='codex',source_identity=?; UPDATE observations SET role='user'", identity); e != nil {
		t.Fatal(e)
	}
	c, _, _ := s.Cursor(ctx, source)
	d.SourceCursor = c
	p.SourceCursor = c
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	p.Decisions = []ReconciliationDecision{d}
	if e := s.PublishReconciliationCandidateSet(ctx, p); e != nil {
		t.Fatal(e)
	}
	// A verified native completion is known for this message, but the
	// enclosing turn also has another user. No resource claim is safe.
	if err := s.SaveInstructionSpans(ctx, source, c, nil, d.EvidenceID); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"first", "next", "unverified"} {
		next := c
		next.Offset += 77
		next.SourceSize = next.Offset
		next.Fingerprint = s.ScopedID("prefix", label)
		b := Batch{Source: Source{ID: source, Harness: "codex", Type: "jsonl", CursorState: next}, Expected: &c, Outcome: ScanOutcome{Status: "complete"}}
		apply := s.ApplyVerifiedCodexAppend
		if label == "unverified" {
			apply = s.Apply
		}
		if err := apply(ctx, b); err != nil {
			t.Fatal(err)
		}
		if err := s.ReplaceIndexedActivities(ctx, source, next, []IndexedActivity{{ID: s.ScopedID("index", label), Text: "changed file prefix"}}); err != nil {
			t.Fatal(err)
		}
		links, err := s.LinkedRequests(ctx, source, next.Generation, 0, 2000)
		if err != nil || (links[d.EvidenceID] != "") != (label != "unverified") {
			t.Fatal(label, "wrong decision lifetime", err)
		}
		var n int
		if err := s.db.QueryRow("select count(*) from instruction_spans").Scan(&n); err != nil || n != 0 {
			t.Fatal("invented execution")
		}
		c = next
	}
}

func TestJSONLPhysicalRebindPreservesPublicationAndProof(t *testing.T) {
	for _, harness := range []string{"codex", "claude"} {
		t.Run(harness, func(t *testing.T) {
			testJSONLPhysicalRebind(t, harness)
		})
	}
}

func testJSONLPhysicalRebind(t *testing.T, harness string) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	oldIdentity := s.ScopedID("id", "original")
	if _, err := s.db.Exec("UPDATE sources SET harness=?,source_identity=?; UPDATE observations SET role='user'", harness, oldIdentity); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, source)
	decision := p.Decisions[0]
	decision.SourceCursor, p.SourceCursor = cursor, cursor
	decision.Category, decision.Outcome, decision.Links = "semantic", "linked", []string{decision.TaskID}
	p.Decisions = []ReconciliationDecision{decision}
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	if harness == "codex" {
		n := int64(7)
		span := InstructionSpan{Evidence: decision.EvidenceID, Basis: "native-turn", Start: 100, End: 1500,
			First: 0, Last: cursor.Offset - 1, Responses: []CodexResponse{{ID: s.ScopedID("r", "1"), Input: &n, Cached: ptr(0), Output: &n}}}
		if err := s.SaveInstructionSpans(ctx, source, cursor, []InstructionSpan{span}); err != nil {
			t.Fatal(err)
		}
	}
	// First append establishes a non-exact historical proof. The physical
	// rebind must preserve it and keep the original decision and receipt key.
	next := cursor
	next.Offset, next.SourceSize, next.Fingerprint = cursor.Offset+50, cursor.Offset+50, s.ScopedID("next", "bytes")
	if err := s.ApplyVerifiedJSONLAppend(ctx, Batch{Source: Source{ID: source, Harness: harness, Type: "jsonl", CursorState: next},
		Expected: &cursor, Outcome: ScanOutcome{Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	partial := next
	partial.Status = "partial"
	if err := s.Apply(ctx, Batch{Source: Source{ID: source, Harness: harness, Type: "jsonl", CursorState: partial},
		Expected: &next, Outcome: ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "unknown"}}); err != nil {
		t.Fatal(err)
	}
	newIdentity := s.ScopedID("id", "restored")
	rebind := func(prior CursorState) error {
		if harness == "claude" {
			return s.RebindVerifiedClaude(ctx, source, prior, newIdentity)
		}
		return s.RebindVerifiedCodex(ctx, source, "", prior, newIdentity, true)
	}
	if err := rebind(cursor); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale cursor accepted: %v", err)
	}
	if err := rebind(partial); err != nil {
		t.Fatal(err)
	}
	if harness == "codex" {
		r, err := s.TimeReport(ctx, 0, 2000)
		if err != nil || r.AIWork == nil || r.AIWork.Total.TokenEvents != 1 || *r.AIWork.Total.Tokens != 14 || *r.AIWork.Total.Duration != 1400 {
			t.Fatalf("rebound measurements: %+v %v", r.AIWork, err)
		}
	}
	var binding, hash, contextID string
	err := s.db.QueryRow("SELECT source_identity,source_fingerprint,context_id FROM reconciliation_decisions WHERE id=?", decision.ID).Scan(&binding, &hash, &contextID)
	if err != nil || binding != newIdentity || hash != cursor.Fingerprint || contextID != p.ContextID {
		t.Fatalf("decision or receipt provenance changed: %v", err)
	}
}

func TestVerifiedAppendRetainsAssignmentsBeforeResourcesExist(t *testing.T) {
	for _, harness := range []string{"codex", "claude"} {
		t.Run(harness, func(t *testing.T) {
			ctx := context.Background()
			s, _, source, p, _ := reviewCandidateSetFixture(t)
			if _, err := s.db.Exec("UPDATE sources SET harness=?,source_identity=?; UPDATE observations SET role='user'", harness, s.ScopedID("file", harness)); err != nil {
				t.Fatal(err)
			}
			cursor, _, _ := s.Cursor(ctx, source)
			d := p.Decisions[0]
			d.SourceCursor, p.SourceCursor = cursor, cursor
			d.Category, d.Outcome, d.Links, d.SemanticState = "semantic", "linked", []string{d.TaskID}, "assigned"
			p.Decisions, p.SemanticState = []ReconciliationDecision{d}, "assigned"
			if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
				t.Fatal(err)
			}
			for i, stage := range []string{"first append", "completion", "token arrival"} {
				next := cursor
				next.Offset += 64
				next.SourceSize = next.Offset
				next.Fingerprint = s.ScopedID("new prefix", stage)
				if err := s.ApplyVerifiedJSONLAppend(ctx, Batch{Expected: &cursor,
					Source:  Source{ID: source, Type: "jsonl", Harness: harness, CursorState: next},
					Outcome: ScanOutcome{Status: "complete"},
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec("UPDATE observations SET completed_ms=? WHERE id=?", 1200+i, d.EvidenceID); err != nil {
					t.Fatal(err)
				}
				links, err := s.LinkedRequests(ctx, source, next.Generation, 0, 2000)
				if err != nil || links[d.EvidenceID] == "" {
					t.Fatalf("%s: assignment lost before resources: %v", stage, err)
				}
				cursor = next
			}
			if harness == "codex" {
				n := int64(7)
				span := InstructionSpan{Evidence: d.EvidenceID, Basis: "native-turn", Start: 100, End: 1500, First: 0, Last: cursor.Offset - 1, Responses: []CodexResponse{{ID: s.ScopedID("response", "one"), Input: &n, Cached: ptr(0), Output: &n}}}
				for i := 0; i < 2; i++ {
					if err := s.SaveInstructionSpans(ctx, source, cursor, []InstructionSpan{span}); err != nil {
						t.Fatal(err)
					}
					work, err := s.GitPublicationWork(ctx, p.ScopeID, 2000)
					if err != nil || work.Total.Tokens == nil || *work.Total.Tokens != 14 || work.Total.Duration == nil || *work.Total.Duration != 1400 {
						t.Fatalf("enrichment replay: %+v %v", work.Total, err)
					}
				}
			}
			if _, err := s.db.Exec("UPDATE observations SET timestamp_ms=timestamp_ms+1 WHERE id=?", d.EvidenceID); err != nil {
				t.Fatal(err)
			}
			links, err := s.LinkedRequests(ctx, source, cursor.Generation, 0, 2000)
			if err != nil || links[d.EvidenceID] != "" {
				t.Fatalf("changed evidence survived: %v", err)
			}
		})
	}
}

func TestVerifiedSharedTurnPublishesBothRequestsAndOneMeasurement(t *testing.T) {
	ctx := context.Background()
	s, _, source, first, _ := reviewCandidateSetFixture(t)
	if _, err := s.db.Exec("UPDATE sources SET harness='codex'; UPDATE observations SET role='user'"); err != nil {
		t.Fatal(err)
	}
	d := first.Decisions[0]
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	first.Decisions = []ReconciliationDecision{d}
	if err := s.PublishReconciliationCandidateSet(ctx, first); err != nil {
		t.Fatal(err)
	}
	secondEvidence := s.ScopedID("observation", "second user instruction")
	if _, err := s.db.Exec(`INSERT INTO observations(id,source_id,session_id,turn_id,kind,role,timestamp_ms)
		SELECT ?,source_id,session_id,turn_id,kind,role,timestamp_ms+1 FROM observations WHERE id=?`,
		secondEvidence, first.EvidenceID); err != nil {
		t.Fatal(err)
	}
	second := first
	second.EvidenceID, second.CandidateSetID = secondEvidence, s.ScopedID("set", "second")
	d.ID, d.EvidenceID = s.ScopedID("decision", "second"), secondEvidence
	d.CandidateSetID, d.CandidateID = second.CandidateSetID, s.ScopedID("candidate", "second")
	second.Decisions = []ReconciliationDecision{d}
	if err := s.PublishReconciliationCandidateSet(ctx, second); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, source)
	n := int64(4)
	span := InstructionSpan{Evidence: first.EvidenceID, Dependencies: []string{first.EvidenceID, secondEvidence}, Basis: "native-turn",
		Start: 100, End: 1500, First: 0, Last: cursor.Offset - 1,
		Responses: []CodexResponse{{ID: s.ScopedID("response", "shared"), Input: &n, Cached: ptr(0), Output: &n}}}
	for i := 0; i < 2; i++ {
		if err := s.SaveInstructionSpans(ctx, source, cursor, []InstructionSpan{span}); err != nil {
			t.Fatal(err)
		}
		work, err := s.GitPublicationWork(ctx, first.ScopeID, 2000)
		if err != nil || len(work.Requests) != 2 || len(work.Measurements) != 2 ||
			work.Total.Duration == nil || *work.Total.Duration != 1400 || work.Total.Tokens == nil || *work.Total.Tokens != 8 {
			t.Fatalf("invalid shared resource totals: %+v %v", work.Total, err)
		}
		for _, measure := range work.Measurements {
			if len(measure.Requests) != 2 || !measure.Requests[first.EvidenceID] || !measure.Requests[secondEvidence] {
				t.Fatalf("shared resource dependency lost: %+v", measure)
			}
		}
	}
}

func TestVerifiedCodexAbortPublishesTheOriginalOperationWithDuration(t *testing.T) {
	ctx := context.Background()
	s, _, source, plan, _ := reviewCandidateSetFixture(t)
	decision := plan.Decisions[0]
	if _, err := s.db.Exec("UPDATE sources SET harness='codex'; UPDATE observations SET role='user'"); err != nil {
		t.Fatal(err)
	}
	decision.Category, decision.Outcome, decision.Links = "semantic", "linked", []string{decision.TaskID}
	plan.Decisions = []ReconciliationDecision{decision}
	if err := s.PublishReconciliationCandidateSet(ctx, plan); err != nil {
		t.Fatal(err)
	}
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	span := InstructionSpan{Evidence: decision.EvidenceID, Basis: "event-turn", Start: 100, End: 1500, First: 0, Last: cursor.Offset - 1, Interrupted: true}
	var identity [2]string
	for i, measured := range []bool{false, true, true} {
		span.VerifiedAbort = measured
		if err := s.SaveInstructionSpans(ctx, source, cursor, []InstructionSpan{span}); err != nil {
			t.Fatal(err)
		}
		work, err := s.GitPublicationWork(ctx, plan.ScopeID, 2000)
		if err != nil || len(work.Measurements) != 1 {
			t.Fatalf("expected one operation: %v", err)
		}
		for key, m := range work.Measurements {
			if i == 0 {
				identity = key
			}
			if key != identity || (m.Duration != nil) != measured || measured && *m.Duration != 1400 || m.At != 1500 {
				t.Fatalf("unexpected abort projection: %v %+v", key, m)
			}
		}
	}
}
