package clockoli

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	d "github.com/Clockoli/cli/internal/strategyd"
)

const strategyHistoricalBatchSize = 16
const strategyDay = 24 * time.Hour

type strategyBacklogReport struct {
	Historical  int    `json:"historical,omitempty"`
	Recent      int    `json:"recent,omitempty"`
	Unavailable int    `json:"source_unavailable,omitempty"`
	NoCatalog   int    `json:"historical_catalog_unavailable,omitempty"`
	Examined    int    `json:"examined,omitempty"`
	Unprojected int    `json:"native_evidence_not_projected,omitempty"`
	Deferred    int    `json:"deferred,omitempty"`
	Published   int    `json:"published,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

type strategyBacklogPosition struct {
	Priority int
	At       int64
	Evidence string
}

type strategyBacklogObservation struct {
	strategyBacklogPosition
	Source, Agent string
	End           time.Time
}

// The database retains the work itself. This cursor is just a fair scan
// position. It may advance past an unavailable case because the next sweep
// visits that case again, including after a process restart.
func (p strategyBacklogPosition) after(previous strategyBacklogPosition) bool {
	if p.Priority != previous.Priority {
		return p.Priority < previous.Priority
	}
	if p.At != previous.At {
		return p.At < previous.At
	}
	return p.Evidence < previous.Evidence
}

// Historical catalog membership is based on tracked work around the original
// date and the surviving catalog versions that were known by that day's end.
// A missing catalog is a local pending condition, never an unrelated decision.
func strategyHistoricalCatalogDays(records []d.Record, first, last time.Time) map[int64]bool {
	days := make(map[int64]bool)
	for _, r := range records {
		start := time.UnixMilli(max(r.Start+1, r.Known)).UTC()
		end := time.UnixMilli(r.End).UTC().Add(7 * strategyDay)
		if last.Before(end) {
			end = last
		}
		day := start.Truncate(strategyDay)
		if !start.Equal(day) {
			day = day.Add(strategyDay)
		}
		if day.Before(first) {
			day = first
		}
		for ; !day.After(end); day = day.Add(strategyDay) {
			if day.UnixMilli()-int64(7*strategyDay/time.Millisecond) < r.End {
				days[day.UnixMilli()] = true
			}
		}
	}
	return days
}

func strategyBacklogRows(ctx context.Context, root, scope string, records []d.Record, liveStart, now time.Time) ([]strategyBacklogObservation, strategyBacklogReport, error) {
	var report strategyBacklogReport
	u := url.URL{Scheme: "file", Path: sqliteURIPath(filepath.Join(root, "activity.sqlite")), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, report, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `WITH owned AS MATERIALIZED (
		SELECT DISTINCT o.session_id FROM reconciliation_decisions d
		JOIN reconciliation_links l ON l.decision_id=d.id
		JOIN observations o ON o.id=d.evidence_id WHERE d.scope_id=?1
	)
	SELECT o.id,o.timestamp_ms,o.source_id,s.harness,s.status,owned.session_id IS NOT NULL
	FROM observations o JOIN sources s ON s.source_id=o.source_id
	LEFT JOIN owned ON owned.session_id=o.session_id
	WHERE o.role='user' AND o.kind='message' AND o.timestamp_ms<?2
	AND NOT EXISTS(SELECT 1 FROM manual_decisions m WHERE m.obs_id=o.id)
	AND NOT EXISTS(SELECT 1 FROM reconciliation_publications p
		WHERE p.scope_id=?1 AND p.evidence_id=o.id AND p.retired=0
		AND p.semantic_state IN ('assigned','unrelated','legacy_unknown'))
	AND NOT EXISTS(SELECT 1 FROM reconciliation_decisions d
		JOIN reconciliation_links l ON l.decision_id=d.id
		WHERE d.scope_id=?1 AND d.evidence_id=o.id)
	ORDER BY 6 DESC,o.timestamp_ms DESC,o.id DESC`, scope, now.UnixMilli())
	if err != nil {
		return nil, report, err
	}
	defer rows.Close()
	first := liveStart.Truncate(strategyDay)
	for _, r := range records {
		day := time.UnixMilli(r.Start).UTC().Truncate(strategyDay)
		if day.Before(first) {
			first = day
		}
	}
	catalog := strategyHistoricalCatalogDays(records, first, liveStart.Truncate(strategyDay).Add(strategyDay))
	var pending []strategyBacklogObservation
	for rows.Next() {
		var o strategyBacklogObservation
		var status string
		if err := rows.Scan(&o.Evidence, &o.At, &o.Source, &o.Agent, &status, &o.Priority); err != nil {
			return nil, report, err
		}
		if o.At >= liveStart.UnixMilli() {
			report.Recent++
			if status != "complete" {
				report.Unavailable++
			}
			continue
		}
		report.Historical++
		o.End = time.UnixMilli(o.At).UTC().Truncate(strategyDay).Add(strategyDay)
		switch {
		case status != "complete":
			report.Unavailable++
		case !catalog[o.End.UnixMilli()]:
			report.NoCatalog++
		default:
			pending = append(pending, o)
		}
	}
	return pending, report, rows.Err()
}

func strategyHistoricalBatch(pending []strategyBacklogObservation, previous strategyBacklogPosition, selected map[string]bool, generic bool) []strategyBacklogObservation {
	var available []strategyBacklogObservation
	for _, o := range pending {
		if selected[o.Agent] || generic && (o.Agent == "kimi" || o.Agent == "kilocode") {
			available = append(available, o)
		}
	}
	if len(available) == 0 {
		return nil
	}
	start := 0
	for i, o := range available {
		if o.after(previous) {
			start = i
			break
		}
	}
	end := start + 1
	for end < len(available) && end-start < strategyHistoricalBatchSize &&
		available[end].End.Equal(available[start].End) && available[end].Priority == available[start].Priority {
		end++
	}
	return available[start:end]
}

func strategyHistoricalPass(ctx context.Context, store *activitystore.Store, scope, model, root string, collected collectionReport, selected map[string]bool, generic *genericPass, records []d.Record, taskIDs map[string]string, liveStart, now time.Time, depth int, delay time.Duration, runner ap.StructuredRunner, hold bool) (strategyIncrementalSummary, error) {
	var result strategyIncrementalSummary
	pending, report, err := strategyBacklogRows(ctx, root, scope, records, liveStart, now)
	result.Backlog = report
	if err != nil {
		result.Backlog.Reason = "pending_inventory_failed"
		return result, err
	}
	if hold {
		if len(pending) > 0 {
			result.Backlog.Reason = "following_recent_pass_failure"
		}
		return result, nil
	}
	if len(pending) == 0 {
		return result, nil
	}
	dir := filepath.Join(root, "strategy-d-map")
	if err := automaticMapRoot(dir); err != nil {
		return result, err
	}
	path := filepath.Join(dir, "historical-"+scope+".json")
	var previous strategyBacklogPosition
	if err := automaticMapLoad(path, &previous); err != nil {
		return result, err
	}
	historyCtx, stop := context.WithTimeout(ctx, 3*time.Minute)
	defer stop()
	visited := map[string]bool{}
	// A collected day can contain only host envelopes or copied context.
	// Use a bounded local lookahead without consuming another inference slot.
	for probe := 0; probe < 3 && historyCtx.Err() == nil; probe++ {
		batch := strategyHistoricalBatch(pending, previous, selected, generic != nil)
		if len(batch) == 0 {
			report.Reason = "historical_sources_not_ready"
			break
		}
		if visited[batch[0].Evidence] {
			break
		}
		for _, o := range batch {
			visited[o.Evidence] = true
		}
		// A stopped wake cannot lose the case. A completed answer is still
		// recovered from its per-case receipt when the scan returns to it.
		previous = batch[len(batch)-1].strategyBacklogPosition
		if err := automaticMapSave(dir, path, previous); err != nil {
			return result, err
		}
		pass, err := strategyHistoricalEvaluation(historyCtx, store, scope, model, root, collected, generic,
			records, taskIDs, now, depth, delay, runner, batch)
		report.Examined += pass.Backlog.Examined
		report.Deferred += pass.Backlog.Deferred
		report.Unprojected += pass.Backlog.Unprojected
		report.Published += pass.Published
		if err != nil || pass.Calls != 0 || pass.Published != 0 {
			pass.Backlog = report
			return pass, err
		}
	}
	if historyCtx.Err() != nil {
		report.Reason = "historical_projection_budget"
	}
	result.Backlog = report
	return result, nil
}

func strategyHistoricalEvaluation(ctx context.Context, store *activitystore.Store, scope, model, root string,
	collected collectionReport, generic *genericPass, records []d.Record, taskIDs map[string]string, now time.Time,
	depth int, delay time.Duration, runner ap.StructuredRunner, batch []strategyBacklogObservation,
) (strategyIncrementalSummary, error) {
	report := strategyBacklogReport{Examined: len(batch)}
	targets, agents, sources := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, o := range batch {
		targets[o.Evidence], agents[o.Agent], sources[o.Source] = true, true, true
	}
	end := batch[0].End
	eventStart := end.Add(-strategyDay)
	catalogStart := end.Add(-7 * strategyDay)
	events, inputs, deferred, err := strategyAutomaticNative(ctx, store, root, collected, agents, eventStart, end, sources)
	if err == nil && generic != nil && (agents["kimi"] || agents["kilocode"]) {
		more, extra, failure := strategyGenericEvents(ctx, store, generic, eventStart, end)
		events = append(events, more...)
		deferred += extra
		err = failure
	}
	report.Deferred = deferred
	report.Unprojected = len(targets)
	for _, event := range events {
		if targets[event.Evidence] {
			report.Unprojected--
		}
	}
	if err != nil {
		return strategyIncrementalSummary{Backlog: report}, err
	}
	selection, err := strategySelectCases(ctx, store, scope, model, events, records, taskIDs, catalogStart.UnixMilli(), end.UnixMilli(),
		int64(depth), delay.Milliseconds(), strategySelectionOptions{observations: targets, now: now.UnixMilli(), preserveAssigned: true})
	if err != nil {
		return strategyIncrementalSummary{Backlog: report}, err
	}
	selection.packetLimit = 1
	result, err := strategyExecuteSelection(ctx, store, scope, model, root, runner, events, records, taskIDs,
		catalogStart, end, depth, delay, selection, func() error { return verifyCommittedInputs(ctx, store, inputs) })
	report.Published = result.Published
	report.Deferred += result.Deferred + result.RepairDeferred + result.Withheld + result.Awaiting
	result.Backlog = report
	return result, err
}
