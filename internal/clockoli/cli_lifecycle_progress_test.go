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
)

func TestLifecycleProgressScenarios(t *testing.T) {
	now := time.Date(2026, time.December, 29, 10, 30, 0, 0, time.UTC)
	started := now.Add(-12 * time.Second).UnixMilli()
	published := 48
	root := t.TempDir()
	for _, tc := range []struct {
		name   string
		mode   string
		sched  schedulerRuntime
		run    dailyRun
		output clockoligit.AIOutput
		want   []string
	}{
		{"first startup", "running", schedulerRuntime{loaded: true}, dailyRun{}, clockoligit.AIOutput{WriteAccess: "preliminary"}, []string{"waiting for the first scheduled invocation", "History window: seven days", "awaiting verification"}},
		{"initial collection", "running", schedulerRuntime{loaded: true, active: true}, dailyRun{dailyHealth: dailyHealth{Phase: "collecting"}, Started: started}, clockoligit.AIOutput{}, []string{"reading native histories", "first collection in progress", "active for 12s"}},
		{"active attribution", "running", schedulerRuntime{loaded: true, active: true}, dailyRun{dailyHealth: dailyHealth{Phase: "matching"}, Started: started, ProviderState: "active"}, clockoligit.AIOutput{}, []string{"Codex request in progress"}},
		{"pending Git publication", "running", schedulerRuntime{loaded: true, active: true}, dailyRun{Started: started, Publishing: true}, clockoligit.AIOutput{PendingKnown: true, Pending: 48}, []string{"checking or pushing", "Pending publication: 48"}},
		{"successful publication", "running", schedulerRuntime{loaded: true}, dailyRun{Started: started, Finished: now.UnixMilli(), RemoteRecords: &published, Interactions: &lifecycleInteractions{Matched: 48, Unrelated: 71, Unresolved: 5, Technical: 3}}, clockoligit.AIOutput{LastSuccess: &now, PendingKnown: true, WriteAccess: "confirmed"}, []string{"48 matched · 71 unrelated · 5 unresolved", "Verified interactions processed: 124", "3 technical failures", "Confirmed records on Git: 48", "Last successful Git publication:"}},
		{"normal idle", "running", schedulerRuntime{loaded: true, interval: 3 * time.Minute}, dailyRun{Started: started, Finished: now.UnixMilli(), ProviderState: "responded", Sources: []collectionHarness{{Harness: "codex", State: "partial", ErrorCode: "budget", Observations: 1798}}}, clockoligit.AIOutput{PendingKnown: true}, []string{"idle between cycles", "3m0s", "codex partial (budget)", "last request succeeded"}},
		{"provider and Git failure", "running", schedulerRuntime{loaded: true, failed: true}, dailyRun{Started: started, Finished: now.UnixMilli(), ProviderState: "failed", Reason: "semantic_pass_failed"}, clockoligit.AIOutput{LastError: "remote: ssh_unavailable"}, []string{"last scheduled invocation failed", "last request failed", "Publication issue: GitHub SSH unavailable", "Processing issue: semantic pass failed"}},
		{"failed scheduler", "running", schedulerRuntime{}, dailyRun{}, clockoligit.AIOutput{}, []string{"scheduler is not loaded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			renderLifecycleProgress(&out, root, tc.mode, tc.run, tc.sched, true, clockoligit.ShadowStatus{}, tc.output, now)
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q", want)
				}
			}
			if strings.Contains(out.String(), "1798") {
				t.Error("printed raw event totals")
			}
			t.Logf("clockoli status\n%s", &out)
		})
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
	_, err = db.Exec(`CREATE TABLE reconciliation_publications(scope_id,model_id,algorithm_version,prompt_version,semantic_state,retired);
	INSERT INTO reconciliation_publications VALUES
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
	if got := readLifecycleInteractions(root, "own", "chosen"); got == nil || *got != (lifecycleInteractions{1, 1, 1, 1, 1}) {
		t.Fatalf("counts = %+v", got)
	}
}

func TestLifecycleLaunchdIdleIsLoaded(t *testing.T) {
	got := parseLaunchdRuntime("job = {\n\tstate = not running\n\tlast exit code = 0\n\tresource coalition = {\n\t\tstate = active\n\t}\n\trun interval = 180 seconds\n}")
	if got != (schedulerRuntime{loaded: true, interval: 3 * time.Minute}) {
		t.Fatalf("runtime = %+v", got)
	}
}
