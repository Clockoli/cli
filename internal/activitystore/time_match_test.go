//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

func matchFixture(t *testing.T) (*Store, string, string, string) {
	t.Helper()
	s, _, source := fixture(t)
	b := batch(source)
	b.Observations = nil
	for i, at := range []int64{99, 100, 149, 150, 199, 200, 250} {
		b.Observations = append(b.Observations, Observation{ID: s.ScopedID("observation", string(rune('a'+i))), SessionID: b.Sessions[0].ID, TurnID: b.Turns[0].ID, Kind: "message", TimestampMS: at})
	}
	if e := s.Apply(context.Background(), b); e != nil {
		t.Fatal(e)
	}
	a := timeInput("record-a", 100, 200)
	c := timeInput("record-c", 150, 250)
	c.TaskID = "url:https://github.com/acme/project/issues/2"
	c.TaskURL = "https://github.com/acme/project/issues/2"
	if _, e := s.ImportTime(context.Background(), "repo-1", "human", "user-1", []TimeEntryInput{a, c}, true); e != nil {
		t.Fatal(e)
	}
	return s, b.Observations[2].ID, b.Observations[3].ID, b.Observations[4].ID
}
func TestTimeMatcherBoundariesDecisionsAndReport(t *testing.T) {
	s, only, both, late := matchFixture(t)
	ctx := context.Background()
	if _, e := s.ReconcileTime(ctx, 90, 260, 2); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 20; i++ {
		r, e := s.ReconcileTime(ctx, 90, 260, 2)
		if e != nil {
			t.Fatal(e)
		}
		if !r.Partial {
			break
		}
		if i == 19 {
			t.Fatal("never drained")
		}
	}
	first, e := s.ListTimeDecisions(ctx, 99, 101, 10, -1, "")
	if e != nil || len(first.Items) != 2 || first.Items[0].Status != "unmatched" || first.Items[0].CandidateCount != 0 || first.Items[1].CandidateCount != 1 || first.HasMore {
		t.Fatalf("half-open start: %+v %v", first, e)
	}
	ended, e := s.ListTimeDecisions(ctx, 200, 201, 10, -1, "")
	if e != nil || len(ended.Items) != 1 || ended.Items[0].CandidateCount != 1 {
		t.Fatalf("half-open end: %+v %v", ended, e)
	}
	one, e := s.ExplainTime(ctx, only)
	if e != nil || one.Status != "unmatched" || len(one.Candidates) != 1 || one.Candidates[0].Confidence != "low" {
		t.Fatalf("one: %+v %v", one, e)
	}
	two, e := s.ExplainTime(ctx, both)
	if e != nil || two.Status != "ambiguous" || len(two.Candidates) != 2 {
		t.Fatalf("two: %+v %v", two, e)
	}
	if e = s.DecideTime(ctx, both, two.Candidates[0].TaskID, "reject"); e != nil {
		t.Fatal(e)
	}
	two, e = s.ExplainTime(ctx, both)
	if e != nil || len(two.Candidates) != 1 || two.Status != "unmatched" {
		t.Fatalf("rejected: %+v %v", two, e)
	}
	if e = s.DecideTime(ctx, both, two.Candidates[0].TaskID, "confirm"); e != nil {
		t.Fatal(e)
	}
	two, e = s.ExplainTime(ctx, both)
	if e != nil || two.Status != "assigned" || two.TaskID != two.Candidates[0].TaskID {
		t.Fatalf("confirmed: %+v %v", two, e)
	}
	briefs, e := s.ListTimeDecisions(ctx, 90, 260, 100, -1, "")
	if e != nil || len(briefs.Items) != 7 {
		t.Fatalf("briefs: %+v %v", briefs, e)
	}
	for i := 1; i < len(briefs.Items); i++ {
		if briefs.Items[i].TimestampMS < briefs.Items[i-1].TimestampMS {
			t.Fatal("unordered")
		}
	}
	report, e := s.TimeReport(ctx, 90, 260)
	if e != nil || report.HumanTimeMS != 200 || len(report.Harnesses) != 1 || report.Harnesses[0].Assigned != 1 || report.Harnesses[0].Observations != 1 {
		t.Fatalf("report: %+v %v", report, e)
	}
	if len(report.SourceOutcomes) != 1 || report.SourceOutcomes[0].Harness != "hermes" || report.ScopeCount != 1 || report.IncompleteScopeCount != 0 {
		t.Fatalf("coverage/completeness omitted: %+v", report)
	}
	data, _ := json.Marshal(report)
	if strings.Contains(string(data), only) || strings.Contains(string(data), "github.com") {
		t.Fatalf("leak: %s", data)
	}
	x, e := s.ExplainTime(ctx, late)
	if e != nil || len(x.Candidates) != 2 {
		t.Fatalf("late: %+v %v", x, e)
	}
	if _, e = s.ListTimeDecisions(ctx, 90, 260, 1001, -1, ""); e == nil {
		t.Fatal("unbounded listing")
	}
}
func TestTimeMatcherRetrospectiveAndRollback(t *testing.T) {
	s, only, both, _ := matchFixture(t)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		r, e := s.ReconcileTime(ctx, 240, 260, 1)
		if e != nil {
			t.Fatal(e)
		}
		if !r.Partial {
			break
		}
	}
	x, e := s.ExplainTime(ctx, only)
	if e != nil || len(x.Candidates) != 1 {
		t.Fatalf("old range ignored: %+v %v", x, e)
	}
	a := timeInput("record-a", 300, 400)
	if _, e = s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{a}, true); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 20; i++ {
		r, e := s.ReconcileTime(ctx, 240, 260, 1)
		if e != nil {
			t.Fatal(e)
		}
		if !r.Partial {
			break
		}
	}
	x, e = s.ExplainTime(ctx, only)
	if e != nil || len(x.Candidates) != 0 {
		t.Fatalf("old candidate retained: %+v %v", x, e)
	}
	x, e = s.ExplainTime(ctx, both)
	if e != nil || len(x.Candidates) != 0 {
		t.Fatalf("deleted candidate retained: %+v %v", x, e)
	}
	if _, e = s.db.Exec(`CREATE TRIGGER reject_matching BEFORE INSERT ON time_candidates BEGIN SELECT RAISE(ABORT,'blocked'); END`); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{timeInput("record-new", 100, 200), a}, true); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ReconcileTime(ctx, 240, 260, 10); e == nil {
		t.Fatal("expected rollback")
	}
	if timeCount(t, s, "time_ranges") == 0 {
		t.Fatal("queue consumed after failure")
	}
}

func TestTimeDecisionReassignUnrejectAndOrphanSafety(t *testing.T) {
	s, only, both, _ := matchFixture(t)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		r, e := s.ReconcileTime(ctx, 90, 260, 10)
		if e != nil {
			t.Fatal(e)
		}
		if !r.Partial {
			break
		}
	}
	x, e := s.ExplainTime(ctx, both)
	if e != nil || len(x.Candidates) != 2 {
		t.Fatalf("candidates: %+v %v", x, e)
	}
	a, b := x.Candidates[0].TaskID, x.Candidates[1].TaskID
	if e = s.DecideTime(ctx, both, a, "reject"); e != nil {
		t.Fatal(e)
	}
	if e = s.DecideTime(ctx, both, a, "unreject"); e != nil {
		t.Fatal(e)
	}
	x, e = s.ExplainTime(ctx, both)
	if e != nil || len(x.Candidates) != 2 {
		t.Fatalf("veto not reversed: %+v %v", x, e)
	}
	if e = s.DecideTime(ctx, both, a, "confirm"); e != nil {
		t.Fatal(e)
	}
	if e = s.DecideTime(ctx, both, b, "confirm"); e != nil {
		t.Fatal(e)
	}
	x, e = s.ExplainTime(ctx, both)
	if e != nil || x.TaskID != b || x.Status != "assigned" {
		t.Fatalf("reassign: %+v %v", x, e)
	}
	if len(x.DecisionHistory) != 4 || x.DecisionHistory[0].PreviousTaskID != a || x.DecisionHistory[0].TaskID != b || x.HistoryTruncated {
		t.Fatalf("local keyed history unavailable: %+v", x)
	}
	var confirmations int
	if e = s.db.QueryRow(`SELECT count(*) FROM manual_decisions WHERE obs_id=? AND action='confirm'`, both).Scan(&confirmations); e != nil || confirmations != 1 {
		t.Fatalf("confirmations %d %v", confirmations, e)
	}
	var previous, next, action string
	if e = s.db.QueryRow(`SELECT previous_task_id,task_id,action FROM time_decision_history WHERE obs_id=? ORDER BY id DESC LIMIT 1`, both).Scan(&previous, &next, &action); e != nil || previous != a || next != b || action != "confirm" {
		t.Fatalf("reassignment history missing: %q %q %q %v", previous, next, action, e)
	}
	if e = s.DecideTime(ctx, only, s.ScopedID("time-task", "not-a-task"), "confirm"); e == nil {
		t.Fatal("nonexistent task accepted")
	}
	if _, e = s.db.Exec(`DELETE FROM observations WHERE id=?`, both); e != nil {
		t.Fatal(e)
	}
	if e = s.DecideTime(ctx, both, a, "confirm"); e == nil {
		t.Fatal("orphan observation reassigned")
	}
	if _, e = s.ImportTime(ctx, "repo-1", "human", "user-1", nil, true); e != nil {
		t.Fatal(e)
	}
	if e = s.DecideTime(ctx, only, a, "confirm"); e == nil {
		t.Fatal("deleted task assigned")
	}
}

func TestTimeDecisionConcurrentConfirmIsAtomic(t *testing.T) {
	s, _, both, _ := matchFixture(t)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		r, e := s.ReconcileTime(ctx, 90, 260, 10)
		if e != nil {
			t.Fatal(e)
		}
		if !r.Partial {
			break
		}
	}
	x, e := s.ExplainTime(ctx, both)
	if e != nil || len(x.Candidates) != 2 {
		t.Fatalf("candidates: %+v %v", x, e)
	}
	var wg sync.WaitGroup
	for _, task := range x.Candidates {
		wg.Add(1)
		go func(id string) { defer wg.Done(); _ = s.DecideTime(ctx, both, id, "confirm") }(task.TaskID)
	}
	wg.Wait()
	var n int
	if e = s.db.QueryRow(`SELECT count(*) FROM manual_decisions WHERE obs_id=? AND action='confirm'`, both).Scan(&n); e != nil || n > 1 {
		t.Fatalf("concurrent confirmations %d %v", n, e)
	}
	x, e = s.ExplainTime(ctx, both)
	if e != nil {
		t.Fatal(e)
	}
	if n == 1 && (x.Status != "assigned" || x.TaskID == "") {
		t.Fatalf("decision/assignment diverged: %+v", x)
	}
}

func TestTimeMatcherBoundsEmptyHistoricalRanges(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	entries := make([]TimeEntryInput, 0, 24)
	for i := int64(0); i < 24; i++ {
		entries = append(entries, timeInput(string(rune('a'+i)), 100+i*1000, 110+i*1000))
	}
	if _, err := s.ImportTime(ctx, "repo", "human", "actor", entries, true); err != nil {
		t.Fatal(err)
	}
	r, err := s.ReconcileTime(ctx, 1, 2, 2)
	if err != nil || !r.Partial || r.Remaining == 0 {
		t.Fatalf("bounded call consumed all empty ranges: %+v %v", r, err)
	}
}

func TestReportRequiresCurrentTaskWithoutTemporalOverlap(t *testing.T) {
	s, only, _, _ := matchFixture(t)
	ctx := context.Background()
	if _, err := s.ReconcileTime(ctx, 90, 260, 100); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		r, err := s.TimeReport(ctx, 90, 260)
		if err != nil || len(r.Harnesses) != want || want == 1 && (r.Harnesses[0].Observations != 1 || r.Harnesses[0].Assigned != 1) {
			t.Fatalf("assigned observations: %+v %v", r.Harnesses, err)
		}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"unmatched", "ambiguous", "pending", "unattributed_usage_events", "undated_usage_events"} {
			if strings.Contains(string(raw), `"`+field+`":`) {
				t.Fatalf("private field %q in report", field)
			}
		}
	}
	check(0)
	x, err := s.ExplainTime(ctx, only)
	if err != nil || len(x.Candidates) != 1 {
		t.Fatal("missing candidate")
	}
	outside := s.ScopedID("observation", "a") // 99 ms, before either human interval
	if err = s.DecideTime(ctx, outside, x.Candidates[0].TaskID, "confirm"); err != nil {
		t.Fatal(err)
	}
	check(1)
	if _, err = s.ImportTime(ctx, "repo-1", "human", "user-1", nil, true); err != nil {
		t.Fatal(err)
	}
	check(0)
}
