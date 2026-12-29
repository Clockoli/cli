package clockoli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
)

// The ordinary collector reports newly committed native observations and
// usage events independently of whether a semantic pass is due. A changed
// source can add resources to an already assigned instruction.
func strategyCollectionChanged(current, prior []collectionHarness) bool {
	previous := map[string]collectionHarness{}
	for _, h := range prior {
		previous[h.Harness] = h
	}
	for _, h := range current {
		old := previous[h.Harness]
		if h.Observations > 0 || h.UsageEvents > 0 || h.Sources != old.Sources || h.Missing != old.Missing || h.State != old.State {
			return true
		}
	}
	return false
}

// Collection-only wakes never call inference. Publication uses a newly
// authenticated bridge generation; failure leaves local native progress intact.
func strategyPublishAfterCollection(d *dailyRun, report collectionReport, prior []collectionHarness) {
	if d.autonomous {
		return
	}
	if strategyCollectionChanged(report.Harnesses, prior) {
		d.PublishPending = true
	}
	if !d.PublishPending || d.Repo == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if d.InputSource == "git" {
		// Publication is optional and must not wake the browser or force Git
		// retrieval when no authorized output folder is available.
		if _, err := latestCalendarSnapshot(); err != nil {
			return
		}
	}
	mode := d.InputSource
	if mode == "" {
		mode = "bridge"
	}
	transport, freshness, err := loadAttributionInput(ctx, mode)
	if mode == "git" {
		d.InputFreshness = freshness
	}
	if err != nil {
		d.Partial = true
		return
	}
	strategyPublishCollectedAt(d, report, transport)
}

func strategyPublishCollectedAt(d *dailyRun, report collectionReport, transport clockolitime.TransportSnapshot) {
	if transport.Repository.ID != d.Repo || transport.Repository.Branch != d.Branch || transport.Repository.StorageLogin != d.Login {
		d.Partial = true
		return
	}
	now := time.Now()
	limited, pending, err := publishStrategyInputCalendar(transport, now, report.State != "complete")
	if err != nil {
		d.Partial = true
		return
	}
	if pending {
		return
	}
	d.Partial = d.Partial || limited
	d.Publication = now.UnixMilli()
	d.PublishPending = false
}

func (d *dailyRun) applyResourceReconciliation(result resourceReconciliation, diag io.Writer) {
	if result.Deferred > 0 && (result.Deferred != d.Resources.Deferred || result.Reason != d.Resources.Reason || result.Source != d.Resources.Source) {
		fmt.Fprintf(diag, "Resource reconciliation: deferred=%d source=%s reason=%s; independent work can continue; scheduled retry\n",
			result.Deferred, result.Source, result.Reason)
	}
	d.Resources = result
	d.Partial = d.Partial || result.Deferred > 0
}

const receiptReconciliationVersion = 8

// Upgrade previously published ledgers on an ordinary collection wake without
// changing the semantic schedule or sending any new instructions.
func strategyRepairAfterUpgrade(d *dailyRun, report collectionReport, diag io.Writer) bool {
	if d.EvidenceVersion >= receiptReconciliationVersion || d.InputSource != "git" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	selected, _, err := automaticSyncSelectionForAgents(report, false)
	if err != nil {
		return false
	}
	model, _, err := strategyBackgroundRunner()
	if err != nil {
		return false
	}
	transport, freshness, err := loadAttributionInput(ctx, "git")
	d.InputFreshness = freshness
	if err != nil {
		return false
	}
	result, _, err := strategyAutomaticPassWithGeneric(ctx, transport, d.root, report, selected, nil,
		time.Now().UTC(), d.contextDepth, d.reviewAfter, model, nil, true)
	d.applyResourceReconciliation(result.Resources, diag)
	if err != nil {
		return false
	}
	d.EvidenceVersion = receiptReconciliationVersion
	d.Published = result.Published
	d.Partial = d.Partial || result.RepairDeferred > 0
	fmt.Fprintf(diag, "Historical receipt reconciliation: recovered=%d deferred=%d provider_calls=0\n", result.Published, result.RepairDeferred)
	return true
}

// strategyBackgroundMatch is the ordinary semantic pass of the scheduler.
// Native collection, consent, lock, bridge and calendar format are unchanged.
func strategyBackgroundMatch(ctx context.Context, d *dailyRun, transport clockolitime.TransportSnapshot, root string, report collectionReport, selected map[string]bool, deferred int, generic *genericPass, collectionWindow activityWindow, model string, runner ap.StructuredRunner, out, diag io.Writer) int {
	repo := transport.Repository
	if d.Repo != repo.ID || d.Branch != repo.Branch || d.Login != repo.StorageLogin {
		d.dailyHealth = dailyHealth{Repo: repo.ID, Branch: repo.Branch, Login: repo.StorageLogin, Collection: d.Collection, Partial: true}
		d.Interactions, d.RemoteRecords, d.VerifiedRequests = nil, nil, nil
	}
	d.Engine = "strategy-d"
	switch {
	case runner == nil:
		d.ProviderState = "unavailable"
	case d.ProviderState == "" || d.ProviderState == "unavailable":
		d.ProviderState = "available"
	}
	if runner != nil {
		runner = lifecycleProvider{runner, d}
	}
	d.stage("matching")
	result, extra, err := strategyAutomaticPassWithGeneric(ctx, transport, root, report, selected, generic, time.Now().UTC(), d.contextDepth, d.reviewAfter, model, runner)
	if result.lifecycleScope != "" {
		if counts := readLifecycleInteractions(root, result.lifecycleScope, model); counts != nil {
			d.Interactions = counts
		}
	}
	d.NativeDeferred = extra
	deferred += extra
	if result.Backlog.Published > 0 && selected["hermes"] && !collectionWindow.Start.IsZero() {
		parents := reconcilePublishedHistoricalHermes(ctx, root, collectionWindow)
		result.Resources.Refreshed += parents.Refreshed
		result.Resources.Deferred += parents.Deferred
		if result.Resources.Reason == "" {
			result.Resources.Reason, result.Resources.Source = parents.Reason, parents.Source
		}
	}
	d.applyResourceReconciliation(result.Resources, diag)
	d.Backlog = result.Backlog
	if err == nil {
		d.EvidenceVersion = receiptReconciliationVersion
	}
	d.Cases, d.Published, d.Withheld = result.Cases, result.Published, result.Withheld
	d.Calls, d.Deferred = &result.Calls, &deferred
	d.Partial = d.Partial || report.State != "complete" || deferred > 0 || result.Withheld > 0 || result.Invalid > 0 || result.RepairDeferred > 0 || err != nil
	d.Groups = map[string]dailyMatch{"session": {State: "complete", Cases: result.Cases, Calls: d.Calls, Published: result.Published, Deferred: d.Deferred, Withheld: result.Withheld, Invalid: result.Invalid}}
	if b := result.Backlog; b.Historical > 0 || b.Recent > 0 || b.Reason != "" {
		d.Partial = true
		reason := b.Reason
		if reason == "" {
			reason = "collected_observations_awaiting_decision_or_native_proof"
		}
		waiting := b.Historical + b.Recent - b.Published
		d.Groups["backlog"] = dailyMatch{State: "partial", Reason: reason, Published: b.Published, Deferred: &waiting}
	}
	if result.RepairDeferred > 0 {
		d.Groups["ledger"] = dailyMatch{State: "partial", Reason: "confirmed_decision_receipt_replay_deferred", Deferred: &result.RepairDeferred}
	}
	if result.Invalid > 0 {
		group := d.Groups["session"]
		group.State, group.Reason = "partial", "invalid_provider_cases"
		d.Groups["session"] = group
	}
	if err != nil {
		group := d.Groups["session"]
		group.State, group.Reason = "partial", "semantic_pass_failed"
		d.Groups["session"] = group
		d.Reason = "semantic_pass_failed"
	}
	if genericCoverageLimited(generic) {
		d.Partial = true
		d.Groups["generic"] = dailyMatch{State: "partial", Reason: "native_instruction_coverage_incomplete"}
	}
	now := time.Now()
	var limited, outputPending bool
	var publicationErr error
	if !d.autonomous {
		limited, outputPending, publicationErr = publishStrategyInputCalendar(transport, now, d.Partial)
	} else {
		d.PublishPending = false
	}
	d.Partial = d.Partial || limited || publicationErr != nil
	if !d.autonomous && publicationErr == nil && !outputPending {
		d.Publication = now.UnixMilli()
		d.PublishPending = false
		if operation != nil {
			operation.Published = time.Now().UnixMilli()
		}
	}
	if outputPending {
		d.PublishPending = true
	}
	if err != nil || publicationErr != nil {
		if publicationErr != nil {
			d.PublishPending = true
		}
		d.Retry = publicationErr != nil && d.Published > 0
		if err == nil {
			d.Matching = now.UnixMilli()
		}
		if publicationErr != nil {
			d.Reason = "export_unavailable"
		}
		d.Phase = "partial"
		_ = json.NewEncoder(out).Encode(d.Groups)
		return 1
	}
	d.Matching = now.UnixMilli()
	d.Retry = false
	d.Reason = ""
	d.Phase = "ready"
	if d.Partial {
		d.Phase = "partial"
	}
	_ = json.NewEncoder(out).Encode(d.Groups)
	return 0
}

// A direct sync uses the same collector projection, case selection, receipts
// and publication as the background timer, without writing timer state.
func strategyManualMatch(ctx context.Context, transport clockolitime.TransportSnapshot, root string, report collectionReport, selected map[string]bool, deferred int, generic *genericPass, _ activityWindow, model string, runner ap.StructuredRunner, out, diag io.Writer) int {
	result, extra, err := strategyAutomaticPassWithGeneric(ctx, transport, root, report, selected, generic, time.Now().UTC(), 2, 72*time.Hour, model, runner)
	deferred += extra
	partial := report.State != "complete" || deferred > 0 || result.Withheld > 0 || result.Invalid > 0 || err != nil
	groups := map[string]dailyMatch{"session": {State: "complete", Cases: result.Cases, Calls: &result.Calls, Published: result.Published, Deferred: &deferred, Withheld: result.Withheld, Invalid: result.Invalid}}
	if result.Invalid > 0 {
		group := groups["session"]
		group.State, group.Reason = "partial", "invalid_provider_cases"
		groups["session"] = group
	}
	if err != nil {
		group := groups["session"]
		group.State, group.Reason = "partial", "semantic_pass_failed"
		groups["session"] = group
		fmt.Fprintln(diag, "Activity matching incomplete:", err)
	}
	if genericCoverageLimited(generic) {
		partial = true
		groups["generic"] = dailyMatch{State: "partial", Reason: "native_instruction_coverage_incomplete"}
	}
	if limited, pending, e := publishStrategyInputCalendar(transport, time.Now(), partial); e != nil {
		partial = true
		fmt.Fprintln(diag, "Local task calendar unavailable:", e)
	} else if pending {
		fmt.Fprintln(diag, "Attribution saved; calendar output is waiting for an authorized bridge folder.")
	} else if limited {
		partial = true
	}
	if json.NewEncoder(out).Encode(groups) != nil {
		return 1
	}
	if err != nil || partial {
		return 1
	}
	return 0
}

func automaticCodexExecutable() (string, error) {
	if runtime.GOOS == "windows" {
		// The existing read-only provider requires a native executable.
		return exec.LookPath("codex.exe")
	}
	return exec.LookPath("codex")
}

func strategyBackgroundRunner() (string, ap.StructuredRunner, error) {
	model, err := automaticCodexModel()
	if err != nil {
		return "", nil, err
	}
	executable, err := automaticCodexExecutable()
	if err != nil || !filepath.IsAbs(executable) {
		return model, nil, nil
	}
	if _, err := os.Stat(executable); err != nil {
		return model, nil, nil
	}
	return model, ap.Provider{Executable: executable, Model: model}, nil
}
