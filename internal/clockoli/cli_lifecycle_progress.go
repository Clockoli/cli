package clockoli

import (
	"context"
	"database/sql"
	"errors"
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

const providerAuthRequired = "authentication_required"

func (d *dailyRun) matchDue(now time.Time, status func() ap.LoginStatus) bool {
	if d.ProviderState != providerAuthRequired {
		return d.due(now)
	}
	switch status() {
	case ap.LoginSignedOut:
		// A later signed-in result can resume the work on that wake.
		d.AuthRetryAfter = 0
		return false
	case ap.LoginSignedIn:
		// The local login check cannot prove execution will accept the
		// credentials. Allow a retry only after the semantic cooldown.
		if now.UnixMilli() < d.AuthRetryAfter {
			return false
		}
		d.ProviderState, d.AuthRetryAfter = "available", 0
		d.Retry = true
		return true
	default:
		return false
	}
}

func (p lifecycleProvider) RunStructured(ctx context.Context, request ap.BatchRequest, schema []byte) (ap.StructuredResult, error) {
	p.run.ProviderState = "active"
	if progress := p.run.Progress; progress != nil && operation != nil && len(operation.Calls) > 0 {
		call := operation.Calls[len(operation.Calls)-1]
		progress.Packet, progress.PacketStarted = call.Submitted, call.Start
	}
	_ = p.run.persistLocal()
	result, err := p.next.RunStructured(ctx, request, schema)
	p.run.ProviderState, p.run.AuthRetryAfter = "responded", 0
	switch {
	case errors.Is(err, ap.ErrAuthenticationRequired):
		p.run.ProviderState = providerAuthRequired
		p.run.AuthRetryAfter = time.Now().Add(max(p.run.interval, 30*time.Minute)).UnixMilli()
	case err != nil:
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

type lifecycleScreen int

const (
	screenStarting lifecycleScreen = iota
	screenCollecting
	screenMatching
	screenPublishing
	screenWaiting
	screenRetry
	screenBlocked
	screenStopped
)

type lifecycleView struct {
	screen   lifecycleScreen
	header   string
	headline string
	tone     terminalui.Tone
	detail   string
}

func currentLifecycle(mode string, d dailyRun, sched schedulerRuntime, runtimeKnown bool, git clockoligit.ShadowStatus, p clockoligit.AIOutput, now time.Time) lifecycleView {
	active := sched.loaded && sched.active
	if sched.loaded && !runtimeKnown && d.Started > 0 && d.Started <= now.UnixMilli() && now.Sub(time.UnixMilli(d.Started)) < 20*time.Minute {
		active = d.Finished == 0 || d.Publishing
	}
	lastWake := max(d.Started, d.Finished)
	stale := sched.loaded && !active && sched.interval > 0 && lastWake > 0 && now.Sub(time.UnixMilli(lastWake)) > 3*sched.interval
	gitIssue := p.LastError + git.Reason
	retry := d.Retry || d.ProviderState == "failed" || p.LastError != "" || git.Reason == "remote_unavailable"

	switch {
	case mode == "stopped" && sched.loaded:
		return lifecycleView{screenStopped, "Stopping", "STOPPING BACKGROUND TRACKING", terminalui.Active, ""}
	case !sched.loaded && mode == "running":
		return lifecycleView{screenBlocked, "Inactive", "PROCESSING BLOCKED", terminalui.Failure, "The background service is inactive. Run clockoli start."}
	case !sched.loaded:
		return lifecycleView{screenStopped, "Stopped", "TRACKING IS STOPPED", terminalui.Active, "Run clockoli start to resume tracking."}
	case active && d.Publishing:
		return lifecycleView{screenPublishing, "Running", "PUBLISHING TO GITHUB", terminalui.Working, ""}
	case active && d.Phase == "collecting":
		return lifecycleView{screenCollecting, "Running", "COLLECTING AGENT HISTORY", terminalui.Working, ""}
	case active && d.Phase == "matching":
		return lifecycleView{screenMatching, "Running", "MATCHING REQUESTS TO TASKS", terminalui.Working, ""}
	case active && d.Phase == "waiting":
		return lifecycleView{screenStarting, "Running", "CHECKING TASK DATA", terminalui.Working, ""}
	case stale:
		return lifecycleView{screenBlocked, "Overdue", "PROCESSING BLOCKED", terminalui.Failure, "A scheduled run is overdue. Check the background service."}
	case d.ProviderState == providerAuthRequired:
		return lifecycleView{screenBlocked, "Blocked", "CODEX AUTHENTICATION REQUIRED", terminalui.Failure, "Run codex login to continue."}
	case d.ProviderState == "unavailable":
		return lifecycleView{screenBlocked, "Blocked", "PROCESSING BLOCKED", terminalui.Failure, "Make Codex CLI available to the background service."}
	case d.Reason == "git_input_configuration_unavailable" || d.Reason == "git_input_scope_unbound" || d.Reason == "git_input_lineage_unverified":
		return lifecycleView{screenBlocked, "Blocked", "PROCESSING BLOCKED", terminalui.Failure, "Check the Git connection and task history."}
	case d.Backlog.Reason == "pending_inventory_failed":
		return lifecycleView{screenBlocked, "Blocked", "PROCESSING BLOCKED", terminalui.Failure, "Clockoli could not read pending work. Check the local activity store."}
	case strings.Contains(gitIssue, "ssh_unavailable") || strings.Contains(gitIssue, "lineage") ||
		strings.Contains(gitIssue, "unexpected AI changes") || strings.Contains(gitIssue, "push rejected") || strings.Contains(gitIssue, "write access"):
		return lifecycleView{screenBlocked, "Blocked", "PUBLICATION BLOCKED", terminalui.Failure, lifecycleGitIssue(gitIssue)}
	case sched.failed && !retry:
		return lifecycleView{screenBlocked, "Error", "PROCESSING BLOCKED", terminalui.Failure, "The last scheduled run failed. Check the background service."}
	case strings.HasPrefix(d.Reason, "git_input_"):
		return lifecycleView{screenRetry, "Running", "WAITING FOR TASK DATA", terminalui.Active, "Clockoli will check Git again."}
	case retry:
		detail := "Clockoli will try again on a scheduled run."
		if p.LastError != "" || git.Reason == "remote_unavailable" {
			detail = lifecycleGitIssue(gitIssue)
		} else if d.ProviderState == "failed" {
			detail = "The last Codex request failed. Clockoli will check again."
		}
		return lifecycleView{screenRetry, "Running", "WAITING FOR AUTOMATIC RETRY", terminalui.Active, detail}
	case d.Backlog.Reason == "historical_sources_not_ready" && d.Backlog.Published == 0 ||
		d.Interactions != nil && d.Interactions.LocalRejected > 0:
		return lifecycleView{screenBlocked, "Waiting", "PROCESSING BLOCKED", terminalui.Active, "Some requests need more evidence. Clockoli will check again when it becomes available."}
	case active:
		return lifecycleView{screenStarting, "Running", "PREPARING THE NEXT RUN", terminalui.Working, ""}
	case d.Started == 0:
		return lifecycleView{screenStarting, "Starting", "STARTING BACKGROUND TRACKING", terminalui.Working, ""}
	default:
		return lifecycleView{screenWaiting, "Running", "WAITING FOR NEXT COLLECTION", terminalui.Active, ""}
	}
}

func renderLifecycleStatus(ui terminalui.UI, connection clockoligit.ConnectionInfo, mode string, d dailyRun, sched schedulerRuntime, runtimeKnown bool, git clockoligit.ShadowStatus, p clockoligit.AIOutput, now time.Time) {
	view := currentLifecycle(mode, d, sched, runtimeKnown, git, p, now)
	headerTone := view.tone
	if view.header == "Running" && view.screen != screenRetry {
		headerTone = terminalui.Success
	}
	ui.Title("Clockoli", headerTone, view.header)
	switch {
	case sched.loaded && mode == "stopped":
		ui.WatchTrackingStatus("Tracking is stopping")
	case sched.loaded:
		ui.WatchTrackingStatus("Tracking continues")
	case mode == "running":
		ui.WatchTrackingStatus("Tracking inactive")
	default:
		ui.WatchTrackingStatus("Tracking stopped")
	}
	if connection.Repository != "" {
		ui.Text(connection.Repository)
	}
	ui.Blank()
	ui.Emphasis(view.headline)
	ui.Blank()

	switch view.screen {
	case screenCollecting:
		renderCollectionActivity(ui, d, now)
	case screenMatching:
		renderMatchingActivity(ui, d, now)
	case screenPublishing:
		renderPublicationActivity(ui, p, d, now)
	case screenStarting:
		ui.Spinner("Getting ready", now)
		ui.Text("Next · Read agent history")
	case screenWaiting, screenRetry:
		renderNextCollection(ui, d, sched, now)
		if view.detail != "" {
			ui.Text(view.detail)
		}
		if view.screen == screenWaiting {
			ui.Blank()
			if d.SemanticIntervalMS > 0 && d.matchAnchor() > 0 {
				remaining := time.UnixMilli(d.matchAnchor() + d.SemanticIntervalMS).Sub(now)
				if remaining > 0 {
					ui.Text("Matching eligible in " + countdown(remaining))
				} else {
					ui.Text("Matching eligible on the next scheduled run")
				}
			} else {
				ui.Text("Matching begins after eligible work is found")
			}
		}
		renderStatusSummary(ui, d, p, now, view.screen == screenWaiting)
	case screenBlocked, screenStopped:
		ui.Text(view.detail)
		if view.headline == "CODEX AUTHENTICATION REQUIRED" {
			ui.Text("Collected activity remains saved locally.")
		}
		renderStatusSummary(ui, d, p, now, view.screen == screenWaiting)
	}
	if view.screen != screenStopped && view.tone != terminalui.Failure && d.ProviderState != providerAuthRequired {
		ui.Blank()
		ui.Text("No action required.")
	}
}

func renderNextCollection(ui terminalui.UI, d dailyRun, sched schedulerRuntime, now time.Time) {
	if d.Started > 0 && sched.interval > 0 {
		elapsed := now.Sub(time.UnixMilli(d.Started))
		if elapsed >= 0 && elapsed < sched.interval {
			remaining := int64((sched.interval - elapsed + time.Second - 1) / time.Second)
			ui.Emphasis(fmt.Sprintf("%02dm %02ds", remaining/60, remaining%60))
			ui.Meter(int64(elapsed), int64(sched.interval), terminalui.Active)
			return
		}
	}
	ui.Text("Waiting for the scheduler")
}

func renderCollectionActivity(ui terminalui.UI, d dailyRun, now time.Time) {
	if source := d.Collecting; source != nil && source.Index >= 0 && source.Index < source.Total {
		ui.Emphasis(fmt.Sprintf("%s · source %d of %d", agentDisplayName(source.Harness), source.Index+1, source.Total))
		ui.Meter(int64(source.Index), int64(source.Total), terminalui.Working)
		checks := fmt.Sprintf("%d / %d sources checked", source.Index, source.Total)
		if source.CheckedBytes > 0 {
			checks += " · " + nativeSize(source.CheckedBytes) + " verified"
		}
		ui.Spinner(checks+" · "+stageElapsed(now, d, 0), now)
	} else {
		ui.Scanning(now)
		ui.Text("Finding agent sources · " + stageElapsed(now, d, 0))
	}
	var statuses []string
	for _, source := range d.Sources {
		label := ""
		switch {
		case source.ErrorCode == "budget":
			label = "more to read"
		case source.ErrorCode == "record_incomplete":
			label = "waiting for the last record"
		case source.State == "partial":
			label = "will recheck"
		case source.State == "complete":
			label = "read"
		}
		if label != "" {
			statuses = append(statuses, agentDisplayName(source.Harness)+" "+label)
		}
	}
	if len(statuses) > 0 {
		ui.Text("Last scan · " + strings.Join(statuses, " · "))
	}
	ui.Blank()
	if d.Retry {
		ui.Text("Next · Check requests for matching")
	} else {
		ui.Text("Next · Check for records ready to publish")
	}
}

func agentDisplayName(name string) string {
	switch name {
	case "codex":
		return "Codex"
	case "claude":
		return "Claude Code"
	case "hermes":
		return "Hermes"
	case "opencode":
		return "OpenCode"
	default:
		return "Agent history"
	}
}

func renderMatchingActivity(ui terminalui.UI, d dailyRun, now time.Time) {
	plan := d.Progress
	if plan != nil && plan.Total > 0 && plan.processed() <= plan.Total {
		done := plan.processed()
		ui.Emphasis(fmt.Sprintf("%d / %d requests processed", done, plan.Total))
		ui.Meter(int64(done), int64(plan.Total), terminalui.Working)
		ui.Text(fmt.Sprintf("%d remaining", plan.Total-done))
		ui.Text(decisionSummary(plan.Matched, plan.Unrelated, plan.Unresolved, plan.Technical))
	} else {
		ui.Scanning(now)
	}
	if d.ProviderState == "active" {
		start := int64(0)
		label := "Codex is reviewing requests"
		if plan != nil && plan.Packet > 0 {
			label = fmt.Sprintf("Codex is reviewing %d requests", plan.Packet)
			start = plan.PacketStarted
		}
		ui.Spinner(label+" · "+stageElapsed(now, d, start), now)
	} else {
		ui.Text("Checking requests and decisions · " + stageElapsed(now, d, 0))
	}
	ui.Blank()
	ui.Text("Next · Save decisions and check for records ready to publish")
}

func decisionSummary(matched, unrelated, unresolved, failures int) string {
	summary := fmt.Sprintf("%d matched · %d unrelated · %d unresolved", matched, unrelated, unresolved)
	if failures > 0 {
		summary += fmt.Sprintf(" · %d failed", failures)
	}
	return summary
}

func renderPublicationActivity(ui terminalui.UI, p clockoligit.AIOutput, d dailyRun, now time.Time) {
	switch {
	case p.PendingKnown && p.Pending > 0 && p.Requests != nil && p.Requests.Eligible > 0 && p.Requests.Published < p.Requests.Eligible:
		ui.Emphasis(fmt.Sprintf("%d / %d requests published", p.Requests.Published, p.Requests.Eligible))
		ui.Meter(int64(p.Requests.Published), int64(p.Requests.Eligible), terminalui.Working)
		ui.Spinner(fmt.Sprintf("Syncing %d changes · %s", p.Pending, stageElapsed(now, d, 0)), now)
	case p.PendingKnown && p.Pending > 0:
		ui.Spinner(fmt.Sprintf("Syncing %d changes · %s", p.Pending, stageElapsed(now, d, 0)), now)
	default:
		ui.Scanning(now)
		ui.Text("Checking published records · " + stageElapsed(now, d, 0))
	}
	ui.Blank()
	ui.Text("Next · Verify the update on GitHub")
}

func renderStatusSummary(ui terminalui.UI, d dailyRun, p clockoligit.AIOutput, now time.Time, showSuccess bool) {
	var parts []string
	if p.Requests != nil && p.PendingKnown {
		parts = append(parts, fmt.Sprintf("%d published", p.Requests.Published))
	} else if d.RemoteRecords != nil {
		parts = append(parts, fmt.Sprintf("%d published", *d.RemoteRecords))
	}
	if c := d.Interactions; c != nil {
		parts = append(parts, fmt.Sprintf("%d unrelated", c.Unrelated), fmt.Sprintf("%d unresolved", c.Unresolved))
		if c.Technical > 0 {
			parts = append(parts, fmt.Sprintf("%d failed", c.Technical))
		}
	}
	if len(parts) > 0 {
		ui.Blank()
		ui.Emphasis(strings.Join(parts, " · "))
	}
	if showSuccess && p.Enabled && p.PendingKnown && p.Pending == 0 && p.LastError == "" && p.UnprovenAssignments == 0 {
		ui.Note(terminalui.Success, "All confirmed records published")
	} else if p.PendingKnown && p.Pending > 0 {
		ui.Text(fmt.Sprintf("%d changes still to publish", p.Pending))
	}
	if p.LastSuccess != nil {
		last := p.LastSuccess.Local()
		format := "2 Jan 15:04:05"
		if now.Local().YearDay() == last.YearDay() && now.Local().Year() == last.Year() {
			format = "15:04:05"
		}
		ui.Text("Last sync · " + last.Format(format))
	}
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
