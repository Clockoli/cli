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
	ui := terminalui.New(out)
	active := sched.loaded && sched.active
	if sched.loaded && !runtimeKnown && d.Started > 0 && d.Started <= now.UnixMilli() && now.Sub(time.UnixMilli(d.Started)) < 20*time.Minute {
		active = d.Finished == 0 || d.Publishing
	}
	service, tone := "Stopped", terminalui.Muted
	lastWake := max(d.Started, d.Finished)
	stale := sched.loaded && !active && sched.interval > 0 && lastWake > 0 &&
		now.Sub(time.UnixMilli(lastWake)) > 3*sched.interval
	limited, advancing := false, false
	for _, source := range d.Sources {
		limited = limited || source.ErrorCode == "budget"
		advancing = advancing || source.ErrorCode == "budget" && source.AdvancedBytes > 0
	}
	blocked := d.Backlog.Reason == "historical_sources_not_ready" && d.Backlog.Published == 0 ||
		d.Backlog.Reason == "pending_inventory_failed"
	reviewedBlocked := d.Interactions != nil && d.Interactions.LocalRejected > 0
	processingComplete := !limited && !d.Partial && d.Matching > 0 && d.Collection > 0 &&
		d.Backlog.Recent+d.Backlog.Historical == 0 && p.PendingKnown && p.Pending == 0 && p.LastError == ""

	switch {
	case mode == "stopped" && sched.loaded:
		service, tone = "Stopping", terminalui.Active
	case !sched.loaded && mode == "running":
		service, tone = "Action required", terminalui.Failure
	case stale:
		service, tone = "Scheduler stale", terminalui.Failure
	case sched.loaded && !active && (d.ProviderState == "unavailable" || sched.failed && !d.Retry):
		service, tone = "Action required", terminalui.Failure
	case sched.loaded && d.Started == 0:
		service, tone = "Starting", terminalui.Active
	case sched.loaded && !active && (d.Retry || d.ProviderState == "failed" || p.LastError != "" || git.Reason == "ssh_unavailable" || git.Reason == "remote_unavailable"):
		service, tone = "Retry pending", terminalui.Active
	case sched.loaded && !active && (blocked || reviewedBlocked):
		service, tone = "Processing blocked", terminalui.Active
	case sched.loaded && !active && processingComplete:
		service, tone = "Up to date", terminalui.Success
	case sched.loaded:
		service, tone = "Running", terminalui.Success
	}
	ui.Title("Clockoli", tone, service)
	ui.Blank()
	ui.Field("Repository", connection.Repository)
	ui.Field("Account", connection.Account)
	ui.Blank()

	detailed := active || sched.loaded && (d.Collection == 0 || d.Matching == 0)
	if detailed {
		renderActiveLifecycle(ui, d, active, now)
		ui.Heading("Git synchronization")
	} else {
		ui.Heading("Recent activity")
		if d.Collection > 0 {
			ui.Field("Last collection", statusTime(d.Collection))
		}
		if d.Matching > 0 {
			ui.Field("Last attribution", statusTime(d.Matching))
		}
	}
	if active && d.Publishing {
		ui.Note(terminalui.Active, "Publishing to Git")
	} else if p.LastSuccess != nil {
		ui.Field("Last publication", statusTime(p.LastSuccess.UnixMilli()))
	} else if p.PendingKnown && p.Pending == 0 && p.LastError == "" && git.Reason == "" {
		ui.Field("Git", "Up to date")
	} else {
		ui.Field("Git", "Awaiting verified publication")
	}
	if p.PendingKnown && p.Pending > 0 {
		ui.Field("Pending Git", fmt.Sprintf("%d records", p.Pending))
	}
	if active && d.RemoteRecords != nil {
		ui.Field("Published", fmt.Sprintf("%d records on Git", *d.RemoteRecords))
	}
	if waiting := d.Backlog.Recent + d.Backlog.Historical; waiting > 0 {
		ui.Field("Unverified inventory", fmt.Sprintf("%d observation rows, including technical events", waiting))
	}
	for _, source := range d.Sources {
		if source.State == "partial" {
			why := "collection is incomplete"
			if source.ErrorCode == "budget" {
				why = "collection limit reached. More history can be read on a later cycle"
				if source.AdvancedBytes > 0 {
					why = fmt.Sprintf("collection limit reached · %.1f MiB advanced", float64(source.AdvancedBytes)/(1<<20))
					if source.UnreadBytes > 0 {
						why += fmt.Sprintf(" · %.1f MiB unread in scanned journals", float64(source.UnreadBytes)/(1<<20))
					}
				}
			} else if source.ErrorCode == "record_incomplete" {
				why = "waiting for the last journal record to finish"
			} else if source.ErrorCode != "" {
				why += " (" + strings.ReplaceAll(source.ErrorCode, "_", " ") + ")"
			}
			ui.Note(terminalui.Active, source.Harness+": "+why)
		} else if source.ErrorCode != "" {
			ui.Note(terminalui.Active, source.Harness+": "+strings.ReplaceAll(source.ErrorCode, "_", " "))
		}
	}
	if sched.loaded && !active {
		switch {
		case stale:
			ui.Note(terminalui.Failure, "No recent scheduler wake. Check the background job before restarting it.")
		case blocked:
			ui.Note(terminalui.Active, "Native evidence or task input is unavailable. Clockoli will check again.")
		case limited && advancing:
			ui.Field("Collection state", "Reading bounded history · no action needed")
		case limited:
			ui.Field("Collection state", "More history remains")
		}
		if !stale && sched.interval > 0 && d.Started > 0 {
			next := time.UnixMilli(d.Started).Add(sched.interval)
			if next.After(now) {
				ui.Field("Next collection", "around "+statusTime(next.UnixMilli()))
			} else {
				ui.Field("Next collection", "waiting for scheduler")
			}
		}
		if !stale && d.SemanticIntervalMS > 0 && d.matchAnchor() > 0 {
			due := time.UnixMilli(d.matchAnchor() + d.SemanticIntervalMS)
			if d.Retry {
				ui.Field("Next attribution", "automatic retry on a scheduled wake")
			} else if due.After(now) {
				ui.Field("Next attribution", "eligible from "+statusTime(due.UnixMilli()))
			} else {
				ui.Field("Next attribution", "eligible on the next scheduled wake")
			}
		}
	}
	if !sched.loaded && mode == "running" {
		ui.Note(terminalui.Failure, "The background scheduler is not loaded. Run clockoli start.")
	} else if sched.failed && !active {
		ui.Note(terminalui.Failure, "The last scheduled invocation failed.")
	}
	switch d.ProviderState {
	case "failed":
		ui.Note(terminalui.Active, "The last Codex request failed.")
	case "unavailable":
		ui.Note(terminalui.Failure, "Codex CLI is unavailable to the background service.")
	}
	if p.LastError != "" {
		ui.Note(terminalui.Active, lifecycleGitIssue(p.LastError))
	} else if git.Reason == "ssh_unavailable" || git.Reason == "remote_unavailable" {
		ui.Note(terminalui.Active, "Git connection unavailable. The scheduler will retry.")
	}
	if d.Reason != "" && d.Reason != "git_pending" {
		switch d.Reason {
		case "semantic_pass_failed":
			ui.Note(terminalui.Active, "Attribution pass incomplete.")
		case "semantic_model_unavailable":
			ui.Note(terminalui.Active, "Attribution is waiting for Codex CLI.")
		default:
			ui.Note(terminalui.Active, "Processing: "+strings.ReplaceAll(d.Reason, "_", " "))
		}
	}
	if p.UnprovenAssignments > 0 || p.DeferredMeasurements > 0 {
		ui.Note(terminalui.Active, fmt.Sprintf("%d requests need current evidence · %d measurements deferred", p.UnprovenAssignments, p.DeferredMeasurements))
	}
	if d.NativeDeferred > 0 {
		ui.Note(terminalui.Active, fmt.Sprintf("%d native source checks deferred in the last attribution pass", d.NativeDeferred))
	}
	if d.Resources.Deferred > 0 {
		ui.Note(terminalui.Active, fmt.Sprintf("%d native measurements deferred (%s)", d.Resources.Deferred, strings.ReplaceAll(d.Resources.Reason, "_", " ")))
	}
	if c := d.Interactions; c != nil && c.Awaiting+c.Unresolved+c.Technical > 0 {
		ui.Field("Saved for review", fmt.Sprintf("%d unresolved · %d awaiting a task · %d technical failures", c.Unresolved, c.Awaiting, c.Technical))
	}
	if c := d.Interactions; c != nil && c.LocalRejected > 0 {
		ui.Field("Local validation", fmt.Sprintf("%d requests withheld before inference", c.LocalRejected))
	}
}

func renderActiveLifecycle(ui terminalui.UI, run dailyRun, active bool, now time.Time) {
	ui.Heading("Agent sources")
	if len(run.Sources) == 0 {
		label := "Awaiting discovery"
		if active {
			label = "Discovering agent histories"
		}
		ui.Note(terminalui.Active, label)
	} else {
		for _, source := range run.Sources {
			ui.Field(source.Harness, strings.ReplaceAll(source.State, "_", " "))
		}
	}
	ui.Blank()
	if run.Collection == 0 {
		ui.Heading("Initial collection")
	} else {
		ui.Heading("Collection")
	}
	switch {
	case active && run.Phase == "collecting" && !run.Publishing:
		ui.Note(terminalui.Active, "Reading native histories")
	case run.Collection > 0:
		ui.Field("Last collection", statusTime(run.Collection))
	default:
		ui.Note(terminalui.Active, "Waiting for the first scheduled wake")
	}
	ui.Blank()
	ui.Heading("Attribution")
	progress := run.Progress
	switch {
	case active && run.ProviderState == "active":
		label := "Codex active"
		if progress != nil && progress.Packet > 0 && progress.PacketStarted > 0 && now.UnixMilli() >= progress.PacketStarted {
			elapsed := now.Sub(time.UnixMilli(progress.PacketStarted)).Truncate(time.Second)
			label = fmt.Sprintf("Codex processing %d requests · %s elapsed", progress.Packet, elapsed)
		}
		ui.Note(terminalui.Active, label)
	case active && run.Phase == "matching":
		ui.Note(terminalui.Active, "Preparing or saving verified decisions")
	case run.Matching > 0:
		ui.Field("Last attribution", statusTime(run.Matching))
	default:
		ui.Note(terminalui.Active, "Awaiting first pass")
	}
	if progress != nil && progress.Total > 0 && active {
		valid := progress.Matched + progress.Unrelated + progress.Unresolved
		ui.Text("Verified decisions in this plan")
		if valid == progress.Total && run.Partial {
			ui.Text(fmt.Sprintf("%d / %d · collection incomplete", valid, progress.Total))
		} else {
			ui.Bar(valid, progress.Total)
		}
		ui.Field("Matched", fmt.Sprint(progress.Matched))
		ui.Field("Unrelated", fmt.Sprint(progress.Unrelated))
		ui.Field("Unresolved", fmt.Sprint(progress.Unresolved))
		ui.Field("Technical", fmt.Sprint(progress.Technical))
		ui.Field("Pending", fmt.Sprint(progress.Total-valid-progress.Technical))
	}
	ui.Blank()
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
