package clockoli

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

// strategyAutomaticPass consumes the ordinary collector and bridge snapshot.
// It creates no alternate activity database and never scans a source absent
// from complete collector cursors. The scheduler retains the outer sync lock.
func strategyAutomaticPass(ctx context.Context, transport clockolitime.TransportSnapshot, root string, collected collectionReport, selected map[string]bool, asOf time.Time, depth int, reviewDelay time.Duration, model string, runner ap.StructuredRunner) (strategyIncrementalSummary, int, error) {
	return strategyAutomaticPassWithGeneric(ctx, transport, root, collected, selected, nil, asOf, depth, reviewDelay, model, runner)
}

func strategyAutomaticPassWithGeneric(ctx context.Context, transport clockolitime.TransportSnapshot, root string, collected collectionReport, selected map[string]bool, generic *genericPass, asOf time.Time, depth int, reviewDelay time.Duration, model string, runner ap.StructuredRunner, receiptOnly ...bool) (strategyIncrementalSummary, int, error) {
	var summary strategyIncrementalSummary
	if transport.Snapshot.Completeness != clockolitime.Complete || len(transport.Actors) != 1 || transport.LedgerDestination() == "" || transport.Repository.Branch == "" || transport.Repository.StorageLogin == "" {
		return summary, 0, errors.New("unverified task time scope")
	}
	actor := transport.Actors[0]
	if actor.Name != transport.Repository.StorageLogin || actor.Kind == "" || actor.ID == "" {
		return summary, 0, errors.New("ambiguous task actor")
	}
	for _, r := range transport.Snapshot.Records {
		if r.ActorKind != actor.Kind || r.ActorID != actor.ID || r.StartUTC.IsZero() || r.EndUTC.Before(r.StartUTC) {
			return summary, 0, errors.New("invalid task time record")
		}
	}
	store, err := activitystore.OpenExistingWritable(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		return summary, 0, err
	}
	defer store.Close()
	p := AttributionRunPreparation{Destination: transport.LedgerDestination(),
		StorageLogin: transport.Repository.StorageLogin, ActorKind: actor.Kind, ActorID: actor.ID, AttestUnfiltered: true}
	scopeID := store.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
	if err := store.ImportClockoliSnapshot(ctx, activitystore.TimeImportScope{Destination: p.Destination, StorageLogin: p.StorageLogin, ActorKind: p.ActorKind, ActorID: p.ActorID, CompleteIndexValidated: true}, transport.Snapshot); err != nil {
		return summary, 0, err
	}
	graph, err := clockolitime.VerifiedRelationshipGraph(transport)
	if err != nil {
		return summary, 0, err
	}
	if err := runPreparationTasksWithGraph(ctx, store, p, transport.Snapshot, graph); err != nil {
		return summary, 0, err
	}
	records, tasks, err := strategyIncrementalCatalog(store, scopeID, transport.Snapshot)
	if err != nil {
		return summary, 0, err
	}
	start := asOf.UTC().Add(-7 * 24 * time.Hour)
	events, inputs, deferred, err := strategyAutomaticNative(ctx, store, root, collected, selected, start, asOf.UTC())
	if err != nil {
		return summary, deferred, err
	}
	if generic != nil && !generic.authorized(p) {
		generic = nil
	}
	if generic != nil {
		more, extra, e := strategyGenericEvents(ctx, store, generic, start, asOf.UTC())
		deferred += extra
		if e != nil {
			return summary, deferred, e
		}
		events = append(events, more...)
	}
	if progress, ok := runner.(lifecycleProvider); ok {
		progress.discovered(events, start.UnixMilli(), asOf.UnixMilli())
	}
	// A source that changed after preparation does not prevent a fresh
	// preparation of independent evidence. If anything was already sent,
	// leave the durable receipts for the next wake instead of retrying.
	for attempts := 0; ; attempts++ {
		check := func() error { return verifyCommittedInputs(ctx, store, inputs) }
		selection, failure := strategySelectCases(ctx, store, scopeID, model, events, records, tasks, start.UnixMilli(), asOf.UnixMilli(),
			int64(depth), reviewDelay.Milliseconds(), strategySelectionOptions{preserveAssigned: true})
		var pass strategyIncrementalSummary
		if failure == nil {
			if len(receiptOnly) > 0 && receiptOnly[0] {
				selection.Selected, selection.RetryIDs = nil, nil
			}
			pass, failure = strategyExecuteSelection(ctx, store, scopeID, model, root, runner, events, records, tasks, start, asOf.UTC(), depth, reviewDelay, selection, check)
		}
		pass.Published += summary.Published
		summary, err = pass, failure
		var changed changedMatchingSource
		if !errors.As(err, &changed) || summary.Calls != 0 || attempts >= 3 {
			break
		}
		for key, input := range inputs {
			if input.id == changed.id {
				delete(inputs, key)
			}
		}
		safeEvents := events[:0]
		for _, event := range events {
			if event.Source != changed.id {
				safeEvents = append(safeEvents, event)
			}
		}
		events = safeEvents
		deferred++
	}
	if len(receiptOnly) == 0 || !receiptOnly[0] {
		history, historyErr := strategyHistoricalPass(ctx, store, scopeID, model, root, collected, selected, generic,
			records, tasks, start, asOf.UTC(), depth, reviewDelay, runner, err != nil && summary.Calls != 0)
		summary.Backlog = history.Backlog
		summary.Cases += history.Cases
		summary.Calls += history.Calls
		summary.Packets += history.Packets
		summary.Published += history.Published
		summary.Withheld += history.Withheld
		summary.Invalid += history.Invalid
		summary.RepairDeferred += history.RepairDeferred
		if historyErr != nil && summary.Backlog.Reason == "" {
			summary.Backlog.Reason = "historical_pass_deferred"
		}
	}
	// Reconciliation reads committed links and native prefixes. A failed
	// provider attempt must not withhold already confirmed resources.
	summary.Resources = reconcileCommittedResources(ctx, store, root, inputs)
	summary.lifecycleScope = scopeID
	return summary, deferred, err
}

type resourceReconciliation struct {
	Refreshed int    `json:"refreshed,omitempty"`
	Deferred  int    `json:"deferred,omitempty"`
	Source    string `json:"source,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func reconcileCommittedResources(ctx context.Context, store *activitystore.Store, root string, inputs map[string]committedMatchingInput) (result resourceReconciliation) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	keys := make([]string, 0, len(inputs))
	for key, input := range inputs {
		if input.agent == "codex" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	if len(keys) != 0 {
		// Rotate the bounded pass so a stale source cannot consistently
		// use the first slots while newer sources wait behind it.
		shift := int(time.Now().Unix() / 180 % int64(len(keys)))
		keys = append(keys[shift:], keys[:shift:shift]...)
	}
	for _, key := range keys {
		input := inputs[key]
		if ctx.Err() != nil {
			result.Deferred++
			result.Reason = "resource_pass_time_limit"
			continue
		}
		sourceCtx, stop := context.WithTimeout(ctx, committedResourceDeadline(input.cursor.Offset))
		err := refreshCommittedCodexSource(sourceCtx, store, root, input)
		stop()
		if err == nil {
			result.Refreshed++
			continue
		}
		result.Deferred++
		if result.Source == "" {
			result.Source = input.id[:min(len(input.id), 12)]
			result.Reason = "native_proof_or_resource_write_failed"
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				result.Reason = "native_resource_time_limit"
			case errors.Is(err, activitycollect.ErrNativeResourceDeferred):
				result.Reason = "conflicting_native_usage"
			}
		}
	}
	return result
}

func committedResourceDeadline(bytes int64) time.Duration {
	// The authenticated prefix can be large even when the append is small.
	// Allow for sequential decoding and the ledger transaction, with a
	// bounded slice of the resource pass for any single native source.
	const bytesPerSecond = 24 << 20
	return min(30*time.Second, 7*time.Second+time.Duration(max(0, bytes)/bytesPerSecond)*time.Second)
}

func reconcileBackgroundResources(ctx context.Context, root string, report collectionReport, window activityWindow) resourceReconciliation {
	store, err := activitystore.OpenExistingWritable(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		return resourceReconciliation{Deferred: 1, Reason: "resource_ledger_unavailable"}
	}
	defer store.Close()
	active, err := store.LinkedJSONLSources(ctx, "codex")
	if err != nil {
		return resourceReconciliation{Deferred: 1, Reason: "resource_link_inventory_unavailable"}
	}
	claude := reconcileBackgroundClaudeReasoning(ctx, store)
	if len(active) == 0 {
		claude.add(reconcileBackgroundHermesUsage(ctx, store, root, report, window))
		return claude
	}
	inputs := map[string]committedMatchingInput{}
	if _, _, err := automaticCollectMatchingInputs(ctx, root, report, map[string]bool{"codex": true}, inputs); err != nil {
		return resourceReconciliation{Deferred: 1, Reason: "resource_source_inventory_unavailable"}
	}
	for key, input := range inputs {
		if !active[input.id] {
			delete(inputs, key)
			continue
		}
		input.path = strings.TrimPrefix(key, "codex\x00")
		input.agent = "codex"
		inputs[key] = input
	}
	result := reconcileCommittedResources(ctx, store, root, inputs)
	result.add(claude)
	result.add(reconcileBackgroundHermesUsage(ctx, store, root, report, window))
	return result
}

func (r *resourceReconciliation) add(other resourceReconciliation) {
	r.Refreshed += other.Refreshed
	r.Deferred += other.Deferred
	if r.Reason == "" {
		r.Reason, r.Source = other.Reason, other.Source
	}
}

func reconcileBackgroundClaudeReasoning(ctx context.Context, store *activitystore.Store) (result resourceReconciliation) {
	active, err := store.LinkedJSONLSources(ctx, "claude")
	if err != nil {
		return resourceReconciliation{Deferred: 1, Reason: "claude_reasoning_inventory_unavailable"}
	}
	if len(active) == 0 {
		return result
	}
	sources, err := ai.LocalClaudeSources(ctx)
	if err != nil {
		return resourceReconciliation{Deferred: 1, Reason: "claude_reasoning_discovery_failed"}
	}
	deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for _, source := range sources {
		id, err := store.SourceID("claude", "jsonl", source.Path)
		if err != nil || !active[id] {
			continue
		}
		cursor, ok, err := store.Cursor(deadline, id)
		if err != nil || !ok || cursor.Status != "complete" {
			continue
		}
		if err := activitycollect.CollectClaudeReasoning(deadline, store, source, id, cursor); err != nil {
			result.Deferred++
			result.Reason = "claude_reasoning_proof_deferred"
		}
	}
	return result
}

func reconcileBackgroundHermesUsage(ctx context.Context, store *activitystore.Store, root string, report collectionReport, window activityWindow) resourceReconciliation {
	for _, item := range report.Harnesses {
		if item.Harness == "hermes" && item.Sources != 0 {
			return refreshCommittedHermesUsage(ctx, store, root, window)
		}
	}
	return resourceReconciliation{}
}

func reconcilePublishedHistoricalHermes(ctx context.Context, root string, window activityWindow) resourceReconciliation {
	store, err := activitystore.OpenExistingWritable(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		return resourceReconciliation{Deferred: 1, Reason: "hermes_usage_ledger_unavailable"}
	}
	defer store.Close()
	return refreshCommittedHermesUsage(ctx, store, root, window)
}

func refreshCommittedHermesUsage(ctx context.Context, store *activitystore.Store, root string, window activityWindow) (result resourceReconciliation) {
	// Cold native scans can require both the callback dispatch lookup and
	// the authenticated full-session proof. Keep this bounded independently
	// of Codex and below the ordinary three-minute collection cadence.
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	sources, err := ai.LocalHermesSQLiteSources(ctx)
	if err != nil {
		return resourceReconciliation{Deferred: 1, Reason: "hermes_usage_inventory_unavailable"}
	}
	for _, source := range sources {
		if err := refreshHermesUsageSource(ctx, store, root, source.Path, window); err != nil {
			result.Deferred++
			switch {
			case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
				result.Reason = "hermes_usage_time_limit"
			case errors.Is(err, activitystore.ErrConflict):
				result.Reason = "hermes_usage_snapshot_changed"
			default:
				result.Reason = "hermes_usage_proof_deferred"
			}
		} else {
			result.Refreshed++
		}
	}
	return result
}

func refreshHermesUsageSource(ctx context.Context, store *activitystore.Store, root, path string, window activityWindow) error {
	id, err := store.SourceID("hermes", "sqlite", path)
	if err != nil {
		return err
	}
	cursor, found, err := store.Cursor(ctx, id)
	if err != nil || !found || cursor.Status != "complete" {
		return err
	}
	if cursor.SourceIdentity != activitycollect.SQLiteWindowIdentity(store, "hermes", id, window.Start, window.End) {
		return activitystore.ErrConflict
	}
	linked, err := store.LinkedRequests(ctx, id, cursor.Generation, window.Start.UnixMilli(), window.End.UnixMilli())
	if err != nil || len(linked) == 0 {
		return err
	}
	parts := make([]string, 0, len(linked)+5)
	for evidence, session := range linked {
		parts = append(parts, evidence+session)
	}
	sort.Strings(parts)
	parts = append(parts, id, cursor.Fingerprint, cursor.SourceIdentity, strconv.FormatInt(cursor.Generation, 10))
	if info, err := os.Stat(filepath.Join(filepath.Dir(path), ".hermes_history")); err == nil {
		parts = append(parts, strconv.FormatInt(info.Size(), 10), strconv.FormatInt(info.ModTime().UnixNano(), 10))
	}
	revision := store.ScopedID("hermes-resource-proofs-v5", parts...)
	dir := filepath.Join(root, "strategy-d-map")
	if err := automaticMapRoot(dir); err != nil {
		return err
	}
	marker := filepath.Join(dir, "hermes-usage-"+id+".json")
	var saved string
	if err := automaticMapLoad(marker, &saved); err != nil || saved == revision {
		return err
	}
	history, closeHistory, err := historyFile(path)
	if err != nil {
		return err
	}
	defer closeHistory()
	if err := activitycollect.RefreshLinkedHermesUsage(ctx, store, path, window.Start, window.End, history); err != nil {
		return err
	}
	return automaticMapSave(dir, marker, revision)
}

func refreshCommittedCodexSource(ctx context.Context, store *activitystore.Store, root string, input committedMatchingInput) error {
	linked, err := store.LinkedRequests(ctx, input.id, input.cursor.Generation, 0, math.MaxInt64)
	if err != nil || len(linked) == 0 {
		return err
	}
	parts := make([]string, 0, len(linked)+3)
	for evidence, session := range linked {
		parts = append(parts, evidence+session)
	}
	sort.Strings(parts)
	parts = append(parts, input.id, input.cursor.Fingerprint, strconv.FormatInt(input.cursor.Generation, 10))
	revision := store.ScopedID("strategy-d-codex-spans-v4", parts...)
	dir := filepath.Join(root, "strategy-d-map")
	if err := automaticMapRoot(dir); err != nil {
		return err
	}
	marker := filepath.Join(dir, "spans-"+input.id+".json")
	var saved string
	if err := automaticMapLoad(marker, &saved); err != nil {
		return err
	}
	if saved == revision {
		return activitycollect.CollectCodexReasoning(ctx, store, input.path, input.id, input.cursor, linked, input.prefix)
	}
	if err := activitycollect.CollectCommittedCodex(ctx, store, input.path, input.id, input.cursor, linked, input.prefix); err != nil {
		return err
	}
	return automaticMapSave(dir, marker, revision)
}
