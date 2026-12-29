package clockoli

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockoligit"
	d "github.com/Clockoli/cli/internal/strategyd"
)

func TestLifecycleProgressScenarios(t *testing.T) {
	now := time.Date(2026, time.December, 29, 10, 30, 0, 0, time.UTC)
	started := now.Add(-12 * time.Second).UnixMilli()
	idle := schedulerRuntime{loaded: true, interval: 3 * time.Minute}
	active := schedulerRuntime{loaded: true, active: true, interval: 3 * time.Minute}
	matching := dailyRun{dailyHealth: dailyHealth{Phase: "matching"}, Started: started, ProviderState: "active", Progress: &lifecycleProgress{Total: 40, Packet: 20, PacketStarted: started, Matched: 10, Unrelated: 3, Unresolved: 1}}
	collection := dailyRun{dailyHealth: dailyHealth{Phase: "collecting"}, Started: started, Collecting: &collectionActivity{Harness: "codex", Index: 2, Total: 5, CheckedBytes: 32 << 20}}
	waiting := dailyRun{dailyHealth: dailyHealth{Collection: started, Matching: started}, Started: started, Finished: started, SemanticIntervalMS: (30 * time.Minute).Milliseconds(), Interactions: &lifecycleInteractions{Matched: 50, Unrelated: 2, Unresolved: 1}, Progress: &lifecycleProgress{Total: 1000}}
	for _, tc := range []struct {
		name   string
		mode   string
		sched  schedulerRuntime
		run    dailyRun
		git    clockoligit.AIOutput
		want   []string
		absent []string
	}{
		{"startup", "running", idle, dailyRun{}, clockoligit.AIOutput{}, []string{"STARTING BACKGROUND TRACKING", "Getting ready"}, []string{"published", "WAITING FOR NEXT COLLECTION"}},
		{"discovering", "running", active, dailyRun{dailyHealth: dailyHealth{Phase: "collecting"}, Started: started, Retry: true}, clockoligit.AIOutput{}, []string{"COLLECTING AGENT HISTORY", "Finding agent sources", "Check requests for matching"}, []string{"sources checked", "published"}},
		{"collection", "running", active, collection, clockoligit.AIOutput{}, []string{"COLLECTING AGENT HISTORY", "Codex · source 3 of 5", "2 / 5 sources checked", "32.0 MiB verified", "12s elapsed"}, []string{"requests processed", "PUBLISHING TO GITHUB"}},
		{"matching", "running", active, matching, clockoligit.AIOutput{}, []string{"MATCHING REQUESTS TO TASKS", "14 / 40 requests processed", "26 remaining", "10 matched · 3 unrelated · 1 unresolved", "Codex is reviewing 20 requests · 12s elapsed"}, []string{"sources checked", "WAITING FOR NEXT COLLECTION"}},
		{"publishing", "running", active, dailyRun{Started: started, Publishing: true}, clockoligit.AIOutput{PendingKnown: true, Pending: 42, Requests: &clockoligit.AIRequestProgress{Published: 10, Eligible: 50}}, []string{"PUBLISHING TO GITHUB", "10 / 50 requests published", "Syncing 42 changes"}, []string{"requests processed", "All confirmed records published"}},
		{"waiting", "running", idle, waiting, clockoligit.AIOutput{Enabled: true, PendingKnown: true, LastSuccess: &now, Requests: &clockoligit.AIRequestProgress{Published: 50, Eligible: 50}}, []string{"WAITING FOR NEXT COLLECTION", "02m 48s", "Matching eligible in 29m 48s", "50 published · 2 unrelated · 1 unresolved", "All confirmed records published", "Last sync"}, []string{"1000", "requests processed", "COLLECTING AGENT HISTORY"}},
		{"retry", "running", idle, dailyRun{Started: started, Retry: true, ProviderState: "failed"}, clockoligit.AIOutput{}, []string{"WAITING FOR AUTOMATIC RETRY", "last Codex request failed", "02m 48s"}, []string{"Remaining", "CHECKING TASK DATA"}},
		{"authentication", "running", idle, dailyRun{Started: started, ProviderState: providerAuthRequired}, clockoligit.AIOutput{}, []string{"CODEX AUTHENTICATION REQUIRED", "Run codex login to continue.", "Collected activity remains saved locally."}, []string{"No action required", "WAITING FOR AUTOMATIC RETRY"}},
		{"git connectivity", "running", idle, dailyRun{Started: started}, clockoligit.AIOutput{LastError: "remote_unavailable"}, []string{"WAITING FOR AUTOMATIC RETRY", "The scheduler will retry."}, []string{"PUBLICATION BLOCKED", "Check write access"}},
		{"git permission", "running", idle, dailyRun{Started: started}, clockoligit.AIOutput{LastError: "push rejected"}, []string{"PUBLICATION BLOCKED", "Check write access"}, []string{"No action required", "WAITING FOR AUTOMATIC RETRY"}},
		{"blocked", "running", idle, dailyRun{Started: started, ProviderState: "unavailable"}, clockoligit.AIOutput{}, []string{"PROCESSING BLOCKED", "Make Codex CLI available"}, []string{"WAITING FOR NEXT COLLECTION", "No action required"}},
		{"inactive", "running", schedulerRuntime{}, dailyRun{}, clockoligit.AIOutput{}, []string{"PROCESSING BLOCKED", "Run clockoli start"}, []string{"No action required"}},
		{"stopped", "stopped", schedulerRuntime{}, waiting, clockoligit.AIOutput{}, []string{"TRACKING IS STOPPED", "Run clockoli start"}, []string{"02m 48s", "WATCH FOR NEXT COLLECTION"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			renderLifecycleProgress(&out, clockoligit.ConnectionInfo{Repository: "example/time"}, tc.mode, tc.run, tc.sched, true, clockoligit.ShadowStatus{}, tc.git, now)
			for _, text := range tc.want {
				if !strings.Contains(out.String(), text) {
					t.Errorf("missing %q:\n%s", text, out.String())
				}
			}
			for _, text := range tc.absent {
				if strings.Contains(out.String(), text) {
					t.Errorf("unexpected %q:\n%s", text, out.String())
				}
			}
		})
	}
}

func TestLifecycleMatchingDoesNotAdvanceDuringProviderCall(t *testing.T) {
	now := time.Unix(1000, 0)
	active := schedulerRuntime{loaded: true, active: true}
	run := dailyRun{dailyHealth: dailyHealth{Phase: "matching"}, Started: now.UnixMilli(), ProviderState: "active", Progress: &lifecycleProgress{Total: 30, Packet: 20, PacketStarted: now.UnixMilli(), Matched: 10}}
	render := func(t time.Time) string {
		var out bytes.Buffer
		renderLifecycleProgress(&out, clockoligit.ConnectionInfo{}, "running", run, active, true, clockoligit.ShadowStatus{}, clockoligit.AIOutput{}, t)
		return out.String()
	}
	for _, at := range []time.Time{now, now.Add(10 * time.Second)} {
		if result := render(at); !strings.Contains(result, "10 / 30 requests processed") || !strings.Contains(result, "20 remaining") {
			t.Fatalf("invented progress: %s", result)
		}
	}
	run.Progress.Matched = 30
	if got := render(now.Add(11 * time.Second)); !strings.Contains(got, "30 / 30 requests processed") {
		t.Fatalf("verified progress not reflected: %s", got)
	}
}

func TestLifecycleProgressUsesPersistedVerifiedResults(t *testing.T) {
	run := dailyRun{root: t.TempDir()}
	p := lifecycleProvider{run: &run}
	p.prepare([]d.Packet{{Sessions: []d.Session{{Evaluate: make([]d.Turn, 2), Context: make([]d.Turn, 1)}}}, {Sessions: []d.Session{{Evaluate: make([]d.Turn, 3)}}}})
	p.verified(map[string]strategyIncrementalResult{
		"a": {Owner: "T1"}, "b": {Owner: "unrelated"}, "c": {Owner: "unresolved"}, "d": {Owner: d.TechnicalFailure},
	})
	loaded := dailyRun{root: run.root}
	if err := loaded.read(); err != nil || loaded.Progress == nil {
		t.Fatalf("read progress: %+v, %v", loaded.Progress, err)
	}
	want := lifecycleProgress{Total: 5, Matched: 1, Unrelated: 1, Unresolved: 1, Technical: 1}
	if *loaded.Progress != want {
		t.Fatalf("got %+v, want %+v", *loaded.Progress, want)
	}
}

func TestLifecycleProgressReadsOnlySelectedLedgerDecisions(t *testing.T) {
	root := t.TempDir()
	boundary := "2026-12-21T22:11:23.107834Z"
	if err := os.WriteFile(filepath.Join(root, activityWindowFile), []byte(boundary+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := lifecycleBoundary(root); got != boundary {
		t.Fatalf("boundary = %q", got)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE reconciliation_publications(scope_id,model_id,algorithm_version,prompt_version,semantic_state,retired,local_disposition DEFAULT '',case_context_id DEFAULT 'case',context_id DEFAULT 'packet');
	INSERT INTO reconciliation_publications(scope_id,model_id,algorithm_version,prompt_version,semantic_state,retired) VALUES
	('own','chosen','strategy-d','session-d','assigned',0),
	('own','chosen','strategy-d','session-d','unrelated',0),
	('own','chosen','strategy-d','session-d','unresolved',0),
	('own','chosen','strategy-d','session-d','awaiting_task',0),
	('own','chosen','strategy-d','session-d','technical_failure',0),
	('own','chosen','strategy-d','session-d','assigned',1),
	('own','prior','strategy-d','session-d','assigned',0),
	('other','chosen','strategy-d','session-d','assigned',0);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readLifecycleInteractions(root, "own", "chosen"); got == nil || *got != (lifecycleInteractions{1, 1, 1, 1, 1, 0}) {
		t.Fatalf("counts = %+v", got)
	}
}

func TestLifecycleLaunchdIdleIsLoaded(t *testing.T) {
	got := parseLaunchdRuntime("job = {\n\tstate = not running\n\tlast exit code = 0\n\tresource coalition = {\n\t\tstate = active\n\t}\n\trun interval = 180 seconds\n}")
	if got != (schedulerRuntime{loaded: true, interval: 3 * time.Minute}) {
		t.Fatalf("runtime = %+v", got)
	}
}

func TestLifecycleScheduledWaitingAndBlockedProcessing(t *testing.T) {
	now := time.Date(2026, time.December, 29, 10, 30, 0, 0, time.UTC)
	recent := now.Add(-time.Minute).UnixMilli()
	run := dailyRun{dailyHealth: dailyHealth{Collection: recent, Matching: recent, Partial: true}, Started: recent, Finished: recent, SemanticIntervalMS: (30 * time.Minute).Milliseconds()}
	sched := schedulerRuntime{loaded: true, interval: 3 * time.Minute}
	render := func(d dailyRun) string {
		var out bytes.Buffer
		renderLifecycleProgress(&out, clockoligit.ConnectionInfo{}, "running", d, sched, true, clockoligit.ShadowStatus{}, clockoligit.AIOutput{PendingKnown: true, Enabled: true}, now)
		return out.String()
	}
	scheduled := render(run)
	if !strings.Contains(scheduled, "02m 00s") || !strings.Contains(scheduled, "eligible in 29m 00s") || strings.Contains(scheduled, "blocked") {
		t.Fatalf("scheduled wait: %s", scheduled)
	}
	run.Backlog = strategyBacklogReport{Historical: 3, Reason: "historical_sources_not_ready"}
	blocked := render(run)
	if !strings.Contains(blocked, "PROCESSING BLOCKED") || strings.Contains(blocked, "observation rows") {
		t.Fatalf("blocked: %s", blocked)
	}
	run.Started = now.Add(-11 * time.Minute).UnixMilli()
	run.Finished = run.Started
	if stale := render(run); !strings.Contains(stale, "A scheduled run is overdue") || strings.Contains(stale, "Next collection") {
		t.Fatalf("stale: %s", stale)
	}
	run.Started, run.Finished = recent, recent
	run.Backlog = strategyBacklogReport{}
	run.Partial = false
	run.Interactions = &lifecycleInteractions{Matched: 3}
	if complete := render(run); !strings.Contains(complete, "All confirmed records published") {
		t.Fatalf("complete: %s", complete)
	}
}

func TestLifecycleCountsOnlyVerifiedRequestsInProjection(t *testing.T) {
	run := dailyRun{root: t.TempDir()}
	runner := lifecycleProvider{run: &run}
	runner.discovered([]d.Event{
		{Evidence: "good", At: 11}, {Evidence: "good", At: 11}, {Evidence: "outside", At: 9},
		{Evidence: "host", At: 11, Excluded: true}, {Evidence: "history", At: 11, ContextOnly: true},
		{Evidence: "uncertain", At: 11, Supplemental: true}, {Evidence: "future", At: 21},
	}, 10, 20)
	loaded := dailyRun{root: run.root}
	if err := loaded.read(); err != nil || loaded.VerifiedRequests == nil || *loaded.VerifiedRequests != 1 {
		t.Fatalf("verified requests: %+v %v", loaded.VerifiedRequests, err)
	}
}
