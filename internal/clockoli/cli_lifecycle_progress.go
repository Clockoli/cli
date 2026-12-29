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
	d "github.com/Clockoli/cli/internal/strategyd"
	"github.com/Clockoli/cli/internal/terminalui"
)

type lifecycleInteractions struct {
	Matched       int `json:"matched"`
	Unrelated     int `json:"unrelated"`
	Unresolved    int `json:"unresolved"`
	Awaiting      int `json:"awaiting_task"`
	Technical     int `json:"technical_failure"`
	LocalRejected int `json:"local_rejected,omitempty"`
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
		count(CASE WHEN semantic_state='unrelated' AND local_disposition='' THEN 1 END),
		count(CASE WHEN semantic_state='unresolved' THEN 1 END),
		count(CASE WHEN semantic_state='awaiting_task' THEN 1 END),
		count(CASE WHEN semantic_state='technical_failure' AND case_context_id!=context_id THEN 1 END),
 count(CASE WHEN semantic_state='technical_failure' AND case_context_id=context_id THEN 1 END)
		FROM reconciliation_publications WHERE scope_id=? AND algorithm_version='strategy-d'
		AND prompt_version='session-d' AND model_id=? AND retired=0`,
		scope, model).Scan(&c.Matched, &c.Unrelated, &c.Unresolved, &c.Awaiting, &c.Technical, &c.LocalRejected)
	if err != nil {
		return nil
	}
	return &c
}

type lifecycleProvider struct {
	next ap.StructuredRunner
	run  *dailyRun
}

// Progress describes the current prepared plan. Verified outcomes come from
// saved, validated provider receipts. Publication is tracked separately.
type lifecycleProgress struct {
	Total         int   `json:"total"`
	Matched       int   `json:"matched,omitempty"`
	Unrelated     int   `json:"unrelated,omitempty"`
	Unresolved    int   `json:"unresolved,omitempty"`
	Technical     int   `json:"technical,omitempty"`
	Packet        int   `json:"packet,omitempty"`
	PacketStarted int64 `json:"packet_started_ms,omitempty"`
}

func (p lifecycleProgress) processed() int {
	return p.Matched + p.Unrelated + p.Unresolved + p.Technical
}

// This count covers the latest verified recent projection. Older work
// and sources that have yet to be verified are outside its scope.
func (p lifecycleProvider) discovered(events []d.Event, start, end int64) {
	ids := make(map[string]struct{})
	for _, event := range events {
		if event.Evidence != "" && event.At >= start && event.At < end && !event.ContextOnly && !event.Excluded && !event.Supplemental {
			ids[event.Evidence] = struct{}{}
		}
	}
	count := len(ids)
	p.run.VerifiedRequests = &count
	_ = p.run.persistLocal()
}

func (p lifecycleProvider) prepare(packets []d.Packet) {
	progress := &lifecycleProgress{}
	for _, packet := range packets {
		for _, session := range packet.Sessions {
			progress.Total += len(session.Evaluate)
		}
	}
	p.run.Progress = progress
	_ = p.run.persistLocal()
}

func (p lifecycleProvider) verified(results map[string]strategyIncrementalResult) {
	progress := p.run.Progress
	if progress == nil {
		return
	}
	for _, result := range results {
		switch result.Owner {
		case d.TechnicalFailure:
			progress.Technical++
		case "unrelated":
			progress.Unrelated++
		case "unresolved":
			progress.Unresolved++
		default:
			progress.Matched++
		}
	}
	_ = p.run.persistLocal()
}

func (p lifecycleProvider) RunStructured(ctx context.Context, request ap.BatchRequest, schema []byte) (ap.StructuredResult, error) {
	p.run.ProviderState = "active"
	if progress := p.run.Progress; progress != nil && operation != nil && len(operation.Calls) > 0 {
		call := operation.Calls[len(operation.Calls)-1]
		progress.Packet, progress.PacketStarted = call.Submitted, call.Start
	}
	_ = p.run.persistLocal()
	result, err := p.next.RunStructured(ctx, request, schema)
	p.run.ProviderState = "responded"
	if err != nil {
		p.run.ProviderState = "failed"
	}
	_ = p.run.persistLocal()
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
	return time.UnixMilli(ms).Local().Format("2 Jan 2006, 15:04:05 MST")
}

func renderLifecycleProgress(out io.Writer, connection clockoligit.ConnectionInfo, mode string, d dailyRun, sched schedulerRuntime, runtimeKnown bool, git clockoligit.ShadowStatus, p clockoligit.AIOutput, now time.Time) {
	renderLifecycleStatus(terminalui.New(out), connection, mode, d, sched, runtimeKnown, git, p, now)
}

func renderLifecycleStatus(ui terminalui.UI, connection clockoligit.ConnectionInfo, mode string, d dailyRun, sched schedulerRuntime, runtimeKnown bool, git clockoligit.ShadowStatus, p clockoligit.AIOutput, now time.Time) {
	active := sched.loaded && sched.active
	if sched.loaded && !runtimeKnown && d.Started > 0 && d.Started <= now.UnixMilli() && now.Sub(time.UnixMilli(d.Started)) < 20*time.Minute {
		active = d.Finished == 0 || d.Publishing
	}
	collecting := active && !d.Publishing && d.Phase == "collecting"
	matching := active && !d.Publishing && d.Phase == "matching"
	publishing := active && d.Publishing
	lastWake := max(d.Started, d.Finished)
	stale := sched.loaded && !active && sched.interval > 0 && lastWake > 0 && now.Sub(time.UnixMilli(lastWake)) > 3*sched.interval
	limited := false
	for _, source := range d.Sources {
		limited = limited || source.State == "partial" || source.Missing > 0
	}
	blocked := d.Backlog.Reason == "historical_sources_not_ready" && d.Backlog.Published == 0 ||
		d.Backlog.Reason == "pending_inventory_failed" || d.Interactions != nil && d.Interactions.LocalRejected > 0
	gitBlocked := strings.Contains(p.LastError, "ssh_unavailable") || strings.Contains(p.LastError, "lineage") ||
		strings.Contains(p.LastError, "unexpected AI changes") || strings.Contains(p.LastError, "push rejected") || strings.Contains(p.LastError, "write access") ||
		git.Reason == "ssh_unavailable"
	retry := d.Retry || d.ProviderState == "failed" || p.LastError != "" || git.Reason == "remote_unavailable"
	complete := !limited && !d.Partial && d.NativeDeferred == 0 && d.Resources.Deferred == 0 &&
		p.UnprovenAssignments == 0 && p.DeferredMeasurements == 0 && d.Matching > 0 && d.Collection > 0 &&
		d.Backlog.Recent+d.Backlog.Historical == 0 && p.Enabled && p.PendingKnown && p.Pending == 0 &&
		d.Interactions != nil && d.Interactions.Awaiting+d.Interactions.Unresolved+d.Interactions.Technical == 0

	state, tone, action := "Stopped", terminalui.Muted, "Run clockoli start to resume."
	switch {
	case mode == "stopped" && sched.loaded:
		state, tone, action = "Stopping", terminalui.Active, "No action needed."
	case !sched.loaded && mode == "running":
		state, tone, action = "Scheduler inactive", terminalui.Failure, "Run clockoli start to load the scheduler."
	case !sched.loaded:
	case publishing:
		state, tone, action = "Publishing", terminalui.Active, "No action needed."
	case collecting:
		state, tone, action = "Collecting", terminalui.Active, "No action needed."
	case matching:
		state, tone, action = "Matching", terminalui.Active, "No action needed."
	case stale:
		state, tone, action = "Scheduler stale", terminalui.Failure, "Check the background job. A scheduled wake is overdue."
	case d.ProviderState == "unavailable":
		state, tone, action = "Attribution blocked", terminalui.Failure, "Make Codex CLI available to the background service."
	case d.Reason == "git_input_configuration_unavailable" || d.Reason == "git_input_scope_unbound" || d.Reason == "git_input_lineage_unverified":
		state, tone, action = "Attribution blocked", terminalui.Failure, "Check the verified Git connection and task history."
	case strings.HasPrefix(d.Reason, "git_input_"):
		state, tone, action = "Waiting for task data", terminalui.Active, "Clockoli will retry the Git snapshot. No action needed."
	case gitBlocked:
		state, tone, action = "Publication blocked", terminalui.Failure, lifecycleGitIssue(p.LastError+git.Reason)
	case sched.failed && !retry:
		state, tone, action = "Scheduler error", terminalui.Failure, "Check the last scheduled invocation."
	case retry:
		state, tone, action = "Waiting for automatic retry", terminalui.Active, "No action needed. Clockoli will check again."
	case blocked:
		state, tone, action = "Processing blocked", terminalui.Active, "Clockoli will recheck available evidence. No action needed."
	case active:
		state, tone, action = "Preparing the next cycle", terminalui.Active, "No action needed."
	case d.Started == 0:
		state, tone, action = "Starting", terminalui.Active, "No action needed. Waiting for the first scheduled wake."
	case complete:
		state, tone, action = "Fully synchronized", terminalui.Success, "No action needed."
	default:
		state, tone, action = "Waiting for the next cycle", terminalui.Muted, "No action needed."
	}
	ui.Title("Clockoli", tone, state)
	if connection.Repository != "" {
		ui.Text(connection.Repository + " · " + connection.Account)
	}
	ui.Field("Action", action)
	ui.Blank()

	ui.Heading("Collection")
	if collecting {
		ui.Field("Stage", "Reading native histories · "+stageElapsed(now, d, 0))
	}
	var committed, unread int64
	for _, source := range d.Sources {
		committed += source.CommittedBytes
		unread += source.UnreadBytes
	}
	if committed > 0 {
		ui.Progress(committed, committed+unread, fmt.Sprintf("%s / %s scanned", nativeSize(committed), nativeSize(committed+unread)))
	}
	if unread > 0 {
		ui.Field("Unread", nativeSize(unread)+" in scanned journals")
	} else if committed == 0 {
		ui.Indeterminate("Native total unknown", collecting, now)
	}
	if count := d.VerifiedRequests; count != nil {
		ui.Field("Human requests", fmt.Sprintf("%d verified in the recent projection", *count))
	} else {
		ui.Field("Human requests", "Awaiting native verification")
	}
	if sched.loaded && !collecting && !stale {
		due := time.UnixMilli(d.Started).Add(sched.interval)
		if sched.interval > 0 && d.Started > 0 && due.After(now) {
			ui.Field("Next collection", "in "+countdown(due.Sub(now)))
		} else {
			ui.Field("Next collection", "waiting for scheduler")
		}
	}
	for _, source := range d.Sources {
		switch source.ErrorCode {
		case "":
			continue
		case "budget":
			ui.Note(terminalui.Active, source.Harness+" history continues next cycle")
		case "record_incomplete":
			ui.Note(terminalui.Active, source.Harness+" is waiting for the last journal record")
		default:
			ui.Note(terminalui.Active, source.Harness+" collection needs another check ("+strings.ReplaceAll(source.ErrorCode, "_", " ")+")")
		}
	}

	ui.Blank()
	ui.Heading("Attribution")
	if matching {
		label := "Preparing or saving decisions"
		started := int64(0)
		if d.ProviderState == "active" {
			label = "Codex processing"
			if p := d.Progress; p != nil && p.Packet > 0 {
				label += fmt.Sprintf(" %d requests", p.Packet)
				started = p.PacketStarted
			}
		}
		ui.Field("Stage", label+" · "+stageElapsed(now, d, started))
	}
	if plan := d.Progress; matching && plan != nil && plan.Total > 0 {
		done := plan.processed()
		ui.Progress(int64(done), int64(plan.Total), fmt.Sprintf("%d / %d in this plan", done, plan.Total))
		renderDecisions(ui, plan.Matched, plan.Unrelated, plan.Unresolved, plan.Technical)
		ui.Field("Remaining", fmt.Sprintf("%d in this plan", max(0, plan.Total-done)))
	} else {
		if plan := d.Progress; plan != nil && plan.Total > 0 {
			ui.Progress(int64(plan.processed()), int64(plan.Total), fmt.Sprintf("%d / %d in the last plan", plan.processed(), plan.Total))
		} else {
			ui.Indeterminate("Eligible request total unknown", matching, now)
		}
		if c := d.Interactions; c != nil {
			ui.Field("Processed", fmt.Sprintf("%d saved decisions", c.Matched+c.Unrelated+c.Unresolved+c.Technical+c.LocalRejected))
			renderDecisions(ui, c.Matched, c.Unrelated, c.Unresolved, c.Technical+c.LocalRejected)
			if c.Awaiting > 0 {
				ui.Field("Remaining", fmt.Sprintf("Unknown · %d awaiting a task", c.Awaiting))
			} else if complete {
				ui.Field("Remaining", "No verified work pending")
			} else {
				ui.Field("Remaining", "Unknown until verified")
			}
		}
	}
	switch {
	case !sched.loaded || stale || matching:
	case d.Retry || d.ProviderState == "failed":
		ui.Field("Next attribution", "retry on a scheduled wake")
	case d.SemanticIntervalMS > 0 && d.matchAnchor() > 0:
		due := time.UnixMilli(d.matchAnchor() + d.SemanticIntervalMS)
		if due.After(now) {
			ui.Field("Next attribution", "eligible in "+countdown(due.Sub(now)))
		} else {
			ui.Field("Next attribution", "eligible on the next wake")
		}
	case d.Matching == 0:
		ui.Field("Next attribution", "awaiting first eligible work")
	}
	if d.ProviderState == "failed" && !matching {
		ui.Note(terminalui.Active, "Last Codex request failed")
	}
	if blocked && !matching && d.NativeDeferred > 0 {
		ui.Note(terminalui.Active, "Native evidence needs another check")
	}
	if d.Interactions != nil && d.Interactions.LocalRejected > 0 {
		ui.Note(terminalui.Active, fmt.Sprintf("%d requests withheld before inference", d.Interactions.LocalRejected))
	}

	ui.Blank()
	ui.Heading("Git synchronization")
	if publishing {
		ui.Field("Stage", "Publishing to Git · "+stageElapsed(now, d, 0))
	}
	if counts := p.Requests; p.PendingKnown && counts != nil {
		if counts.Eligible > 0 {
			ui.Progress(int64(counts.Published), int64(counts.Eligible), fmt.Sprintf("%d / %d published", counts.Published, counts.Eligible))
		} else {
			ui.Field("Published", "0 eligible requests")
		}
	} else if d.RemoteRecords != nil {
		ui.Field("Published", fmt.Sprintf("%d at last verification · eligible total unknown", *d.RemoteRecords))
	} else {
		ui.Indeterminate("Publication total unknown", publishing, now)
	}
	if p.PendingKnown {
		ui.Field("Pending Git", fmt.Sprintf("%d record changes", p.Pending))
	} else {
		ui.Field("Pending Git", "Awaiting verification")
	}
	if p.LastSuccess != nil {
		ui.Field("Last publication", statusTime(p.LastSuccess.UnixMilli()))
	}
	if !gitBlocked && p.LastError != "" {
		ui.Note(terminalui.Active, lifecycleGitIssue(p.LastError))
	} else if git.Reason == "remote_unavailable" {
		ui.Note(terminalui.Active, "Git connection unavailable. The scheduler will retry.")
	}
	if p.UnprovenAssignments > 0 || p.DeferredMeasurements > 0 {
		ui.Note(terminalui.Active, fmt.Sprintf("%d requests need current evidence · %d measurements deferred", p.UnprovenAssignments, p.DeferredMeasurements))
	}
}

func renderDecisions(ui terminalui.UI, matched, unrelated, unresolved, failures int) {
	ui.Text(fmt.Sprintf("Matched %d · Unrelated %d · Unresolved %d · Technical failures %d", matched, unrelated, unresolved, failures))
}

func nativeSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

func countdown(delta time.Duration) string {
	seconds := int64(max(0, delta) / time.Second)
	if delta%time.Second > 0 {
		seconds++
	}
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	if seconds < 3600 {
		return fmt.Sprintf("%dm %02ds", seconds/60, seconds%60)
	}
	return fmt.Sprintf("%dh %02dm", seconds/3600, (seconds%3600)/60)
}

func stageElapsed(now time.Time, d dailyRun, start int64) string {
	if start == 0 {
		start = d.StageStarted
	}
	if start == 0 {
		start = d.Started
	}
	if start == 0 || start > now.UnixMilli() {
		return "elapsed time unavailable"
	}
	return countdown(now.Sub(time.UnixMilli(start)).Truncate(time.Second)) + " elapsed"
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
