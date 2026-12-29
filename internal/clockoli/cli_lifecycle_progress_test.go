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
	collected := dailyHealth{Collection: started, Matching: started}
	matching := dailyHealth{Phase: "matching"}
	idle := schedulerRuntime{loaded: true}
	busy := schedulerRuntime{loaded: true, active: true}
	connection := clockoligit.ConnectionInfo{Repository: "example/time", Account: "example"}
	for _, tc := range []struct {
		name   string
		sched  schedulerRuntime
		run    dailyRun
		output clockoligit.AIOutput
		want   []string
		absent []string
	}{
		{"first startup", idle, dailyRun{}, clockoligit.AIOutput{}, []string{"Starting", "Waiting for the first scheduled wake"}, []string{"Up to date", "100%"}},
		{"initial collection", busy, dailyRun{dailyHealth: dailyHealth{Phase: "collecting"}, Started: started}, clockoligit.AIOutput{}, []string{"Initial collection", "Discovering agent histories", "Reading native histories"}, []string{" / "}},
		{"active attribution", busy, dailyRun{dailyHealth: matching, Started: started, ProviderState: "active", Progress: &lifecycleProgress{Total: 124, Packet: 124, PacketStarted: started}}, clockoligit.AIOutput{}, []string{"Codex processing 124 requests · 12s elapsed", "0 / 124"}, []string{"100%"}},
		{"known progress", busy, dailyRun{dailyHealth: matching, Started: started, Progress: &lifecycleProgress{Total: 124, Matched: 21, Unrelated: 25, Unresolved: 2, Technical: 3}}, clockoligit.AIOutput{}, []string{"[#########---------------] 48 / 124", "Matched           21", "Unrelated         25", "Unresolved        2", "Technical         3", "Pending           73"}, nil},
		{"partial collection with finished plan", busy, dailyRun{dailyHealth: dailyHealth{Phase: "matching", Partial: true}, Progress: &lifecycleProgress{Total: 1, Matched: 1}}, clockoligit.AIOutput{}, []string{"1 / 1 · collection incomplete"}, []string{"[####"}},
		{"pending publication", busy, dailyRun{Started: started, Publishing: true}, clockoligit.AIOutput{PendingKnown: true, Pending: 48}, []string{"Publishing to Git", "Pending Git       48 records"}, nil},
		{"normal idle", idle, dailyRun{dailyHealth: collected, Started: started, Finished: now.UnixMilli(), Progress: &lifecycleProgress{Total: 124}, ProviderState: "responded", Sources: []collectionHarness{{Harness: "codex", State: "partial", ErrorCode: "budget", Observations: 1798}}}, clockoligit.AIOutput{PendingKnown: true, LastSuccess: &now}, []string{"Running", "Last collection", "Last attribution", "Last publication", "collection limit reached"}, []string{"Initial collection", " / 124", "Agent sources", "1798"}},
		{"provider and Git failure", idle, dailyRun{dailyHealth: collected, Started: started, Retry: true, ProviderState: "failed", Reason: "semantic_pass_failed"}, clockoligit.AIOutput{LastError: "remote: ssh_unavailable"}, []string{"Retry pending", "last Codex request failed", "GitHub SSH unavailable", "Attribution pass incomplete"}, []string{"Up to date"}},
		{"failed scheduler", schedulerRuntime{}, dailyRun{}, clockoligit.AIOutput{}, []string{"Action required", "scheduler is not loaded"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			renderLifecycleProgress(&out, connection, "running", tc.run, tc.sched, true, clockoligit.ShadowStatus{}, tc.output, now)
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in:\n%s", want, &out)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(out.String(), absent) {
					t.Errorf("unexpected %q in:\n%s", absent, &out)
				}
			}
		})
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
		renderLifecycleProgress(&out, clockoligit.ConnectionInfo{}, "running", d, sched, true, clockoligit.ShadowStatus{}, clockoligit.AIOutput{PendingKnown: true}, now)
		return out.String()
	}
	scheduled := render(run)
	if !strings.Contains(scheduled, "Next collection") || !strings.Contains(scheduled, "Next attribution") || strings.Contains(scheduled, "blocked") {
		t.Fatalf("scheduled wait: %s", scheduled)
	}
	run.Backlog = strategyBacklogReport{Historical: 3, Reason: "historical_sources_not_ready"}
	blocked := render(run)
	if !strings.Contains(blocked, "Processing blocked") || !strings.Contains(blocked, "observation rows, including technical events") {
		t.Fatalf("blocked: %s", blocked)
	}
	run.Started = now.Add(-11 * time.Minute).UnixMilli()
	run.Finished = run.Started
	if stale := render(run); !strings.Contains(stale, "Scheduler stale") || strings.Contains(stale, "Next collection") {
		t.Fatalf("stale: %s", stale)
	}
	run.Started, run.Finished = recent, recent
	run.Backlog = strategyBacklogReport{}
	run.Partial = false
	if complete := render(run); !strings.Contains(complete, "Up to date") {
		t.Fatalf("complete: %s", complete)
	}
}
