package clockoli

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockoligit"
	"github.com/Clockoli/cli/internal/privatefs"
)

type lifecycleInteractions struct {
	Matched    int `json:"matched"`
	Unrelated  int `json:"unrelated"`
	Unresolved int `json:"unresolved"`
	Awaiting   int `json:"awaiting_task"`
	Technical  int `json:"technical_failure"`
}

// Capture one aggregate for the verified scope and classifier revision of the
// completed pass. Collected message rows can include replay and system input.
func readLifecycleInteractions(root, scope, model string) *lifecycleInteractions {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	path := filepath.Join(root, "activity.sqlite")
	uri := url.URL{Scheme: "file", Path: sqliteURIPath(path), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil
	}
	defer db.Close()
	var c lifecycleInteractions
	err = db.QueryRowContext(ctx, `SELECT
		count(CASE WHEN semantic_state='assigned' THEN 1 END),
		count(CASE WHEN semantic_state='unrelated' THEN 1 END),
		count(CASE WHEN semantic_state='unresolved' THEN 1 END),
		count(CASE WHEN semantic_state='awaiting_task' THEN 1 END),
		count(CASE WHEN semantic_state='technical_failure' THEN 1 END)
		FROM reconciliation_publications WHERE scope_id=? AND algorithm_version='strategy-d'
		AND prompt_version='session-d' AND model_id=? AND retired=0`,
		scope, model).Scan(&c.Matched, &c.Unrelated, &c.Unresolved, &c.Awaiting, &c.Technical)
	if err != nil {
		return nil
	}
	return &c
}

type lifecycleProvider struct {
	next ap.StructuredRunner
	run  *dailyRun
}

func (p lifecycleProvider) RunStructured(ctx context.Context, request ap.BatchRequest, schema []byte) (ap.StructuredResult, error) {
	p.run.ProviderState = "active"
	if operation != nil {
		p.run.ProviderPrepared = operation.Prepared
	}
	_ = p.run.persist()
	result, err := p.next.RunStructured(ctx, request, schema)
	p.run.ProviderState = "responded"
	if err != nil {
		p.run.ProviderState = "failed"
	}
	_ = p.run.persist()
	return result, err
}

func lifecycleBoundary(root string) string {
	p := filepath.Join(root, activityWindowFile)
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(p, info) != 0600 || info.Size() > 36 {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSuffix(string(b), "\n"))
	if err != nil || at.Location() != time.UTC {
		return ""
	}
	return at.Format(time.RFC3339Nano)
}

func statusTime(ms int64) string {
	return time.UnixMilli(ms).Local().Format(time.RFC3339)
}

func renderLifecycleProgress(out io.Writer, root, mode string, d dailyRun, sched schedulerRuntime, runtimeKnown bool, git clockoligit.ShadowStatus, p clockoligit.AIOutput, now time.Time) {
	active := sched.loaded && sched.active
	if sched.loaded && !runtimeKnown && d.Started > 0 && d.Started <= now.UnixMilli() && now.Sub(time.UnixMilli(d.Started)) < 20*time.Minute {
		active = d.Finished == 0 || d.Publishing
	}
	service := "stopped"
	switch {
	case mode == "stopped" && sched.loaded:
		service = "stopping"
	case !sched.loaded && mode == "running":
		service = "failed (scheduler is not loaded)"
	case sched.loaded && sched.failed && !active:
		service = "running (last scheduled invocation failed)"
	case sched.loaded && d.Started == 0:
		service = "starting (waiting for the first scheduled invocation)"
	case active:
		service = "running (cycle active)"
	case sched.loaded:
		service = "running (idle between cycles)"
	}
	fmt.Fprintf(out, "Service: %s\n", service)
	if d.Started > 0 {
		fmt.Fprintf(out, "Last scheduler activity: %s", statusTime(d.Started))
		if active && d.Started <= now.UnixMilli() {
			fmt.Fprintf(out, " · active for %s", now.Sub(time.UnixMilli(d.Started)).Truncate(time.Second))
		}
		fmt.Fprintln(out)
	}
	if sched.interval > 0 {
		fmt.Fprintf(out, "Scheduled collection interval: %s\n", sched.interval)
	}
	switch {
	case active && d.Phase == "collecting" && !d.Publishing:
		fmt.Fprintln(out, "Collection: reading native histories")
	case d.Collection > 0:
		fmt.Fprintf(out, "Last collection: %s\n", statusTime(d.Collection))
	default:
		fmt.Fprintln(out, "Collection: awaiting first results")
	}
	if len(d.Sources) > 0 {
		parts := make([]string, 0, len(d.Sources))
		for _, source := range d.Sources {
			label := strings.ReplaceAll(source.State, "_", " ")
			if source.ErrorCode != "" {
				label += " (" + strings.ReplaceAll(source.ErrorCode, "_", " ") + ")"
			}
			parts = append(parts, source.Harness+" "+label)
		}
		fmt.Fprintln(out, "Native sources:", strings.Join(parts, " · "))
	}
	if d.Collection == 0 && active && d.Phase == "collecting" {
		fmt.Fprintln(out, "Initial import: first collection in progress")
	}
	if boundary := lifecycleBoundary(root); boundary != "" {
		fmt.Fprintln(out, "History collected from:", boundary)
	} else {
		fmt.Fprintln(out, "History window: seven days before the first automatic collection")
	}
	if d.Interactions != nil {
		c := d.Interactions
		fmt.Fprintf(out, "Verified interactions processed: %d · %d matched · %d unrelated · %d unresolved\n",
			c.Matched+c.Unrelated+c.Unresolved, c.Matched, c.Unrelated, c.Unresolved)
		if c.Awaiting+c.Technical > 0 {
			fmt.Fprintf(out, "Deferred cases: %d awaiting a task · %d technical failures\n", c.Awaiting, c.Technical)
		}
	}
	if waiting := d.Backlog.Recent + d.Backlog.Historical; waiting > 0 {
		fmt.Fprintf(out, "Attribution backlog: %d observations awaiting a decision or verification\n", waiting)
	}
	switch {
	case active && d.ProviderState == "active":
		fmt.Fprint(out, "Attribution: Codex request in progress")
		if d.ProviderPrepared > 0 {
			fmt.Fprintf(out, " · %d eligible interactions prepared this wake", d.ProviderPrepared)
		}
		fmt.Fprintln(out)
	case active && d.Phase == "matching":
		fmt.Fprintln(out, "Attribution: preparing or saving verified cases")
	case d.Matching > 0:
		fmt.Fprintln(out, "Last attribution pass:", statusTime(d.Matching))
	default:
		fmt.Fprintln(out, "Attribution: awaiting first pass")
	}
	switch d.ProviderState {
	case "available":
		fmt.Fprintln(out, "Codex provider: executable found, awaiting a successful response")
	case "responded":
		fmt.Fprintln(out, "Codex provider: last request succeeded")
	case "failed":
		fmt.Fprintln(out, "Codex provider: last request failed")
	case "unavailable":
		fmt.Fprintln(out, "Codex provider: unavailable to the background job")
	default:
		if !active || d.ProviderState != "active" {
			fmt.Fprintln(out, "Codex provider: awaiting verification by the background job")
		}
	}
	switch {
	case active && d.Publishing:
		fmt.Fprintln(out, "Git publication: checking or pushing confirmed records")
	case p.LastSuccess != nil:
		fmt.Fprintln(out, "Last successful Git publication:", p.LastSuccess.Local().Format(time.RFC3339))
	default:
		fmt.Fprintln(out, "Git publication: awaiting first check")
	}
	if d.RemoteRecords != nil {
		fmt.Fprintln(out, "Confirmed records on Git:", *d.RemoteRecords)
	}
	if p.PendingKnown {
		fmt.Fprintln(out, "Pending publication:", p.Pending)
	} else {
		fmt.Fprintln(out, "Pending publication: not checked yet")
	}
	if p.WriteAccess != "" {
		fmt.Fprintln(out, "Remote write access:", p.WriteAccess)
	}
	if p.LastError != "" {
		fmt.Fprintln(out, "Publication issue:", lifecycleGitIssue(p.LastError))
	} else if git.Reason == "ssh_unavailable" || git.Reason == "remote_unavailable" {
		fmt.Fprintln(out, "Git connection unavailable. The scheduler will retry.")
	}
	if d.Reason != "" && d.Reason != "git_pending" {
		fmt.Fprintln(out, "Processing issue:", strings.ReplaceAll(d.Reason, "_", " "))
	}
	if d.Retry && !active {
		fmt.Fprintln(out, "Attribution will retry on a scheduled invocation.")
	}
	if p.UnprovenAssignments > 0 || p.DeferredMeasurements > 0 {
		fmt.Fprintf(out, "Reconciliation: %d confirmed requests need current evidence; %d measurements deferred\n", p.UnprovenAssignments, p.DeferredMeasurements)
	}
	if d.Resources.Deferred > 0 {
		fmt.Fprintf(out, "Native resources: %d deferred (%s)\n", d.Resources.Deferred, strings.ReplaceAll(d.Resources.Reason, "_", " "))
	}
}

func lifecycleGitIssue(reason string) string {
	switch {
	case strings.Contains(reason, "ssh_unavailable"):
		return "GitHub SSH unavailable. Check the key available to the background service."
	case strings.Contains(reason, "remote_unavailable"):
		return "GitHub repository unavailable. The scheduler will retry."
	case strings.Contains(reason, "write access") || strings.Contains(reason, "push rejected"):
		return "GitHub rejected the write. Check write access to the personal branch."
	case strings.Contains(reason, "lineage") || strings.Contains(reason, "unexpected AI changes"):
		return "Personal branch changes need verification before publication can continue."
	case strings.Contains(reason, "outcome unknown"):
		return "Push outcome could not be verified. The scheduler will check again."
	default:
		return "Could not verify publication. The scheduler will retry."
	}
}
