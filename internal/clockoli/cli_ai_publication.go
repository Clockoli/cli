package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/agentrecord"
	"github.com/Clockoli/cli/internal/clockoligit"
	"github.com/Clockoli/cli/internal/clockolitime"
)

type aiResult struct {
	Exclusions              map[string]int     `json:"exclusions_by_reason,omitempty"`
	LedgerRequests          int                `json:"ledger_requests,omitempty"`
	LedgerSessions          int                `json:"ledger_native_sessions,omitempty"`
	LedgerDecisions         int                `json:"ledger_candidate_decisions,omitempty"`
	LedgerLinks             int                `json:"ledger_task_links,omitempty"`
	LargestMeasurementBytes int                `json:"largest_record_measurement_bytes,omitempty"`
	LargestMeasurementKinds map[string]int     `json:"largest_record_measurement_kinds,omitempty"`
	Analytics               agentrecord.Report `json:"analytics"`
	Excluded                int                `json:"excluded_requests"`
	Deferred                int                `json:"deferred_unsafe_task_requests"`
	Files                   int                `json:"daily_files"`
	FileBytes               map[string]int     `json:"daily_file_bytes"`
	Bytes                   int                `json:"serialized_bytes"`
	AverageBytes            float64            `json:"average_record_bytes"`
	MaxBytes                int                `json:"maximum_record_bytes"`

	PrivacyValidated bool   `json:"privacy_validated"`
	LocalExecution   *int64 `json:"local_execution_ms,omitempty"`
	LocalTokens      *int64 `json:"local_native_tokens,omitempty"`
	LocalElapsed     *int64 `json:"local_elapsed_ms,omitempty"`
	LocalParity      bool   `json:"local_totals_match"`
	LedgerMS         int64  `json:"ledger_ms"`
	RevisionMS       int64  `json:"change_detection_ms,omitempty"`
	TotalMS          int64  `json:"total_ms"`
}

func runAIPublication(args []string, out, diag io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(diag, "Usage: clockoli attribution git-output plan|verify|flush|disable|status")
		return 2
	}
	action := args[0]
	flags := flag.NewFlagSet("git-output "+action, flag.ContinueOnError)
	flags.SetOutput(diag)
	zone := flags.String("timezone", "", "Clockoli IANA calendar timezone, for example Europe/Berlin")
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 {
		return 2
	}
	if action == "status" || action == "disable" {
		if *zone != "" {
			return 2
		}
		var err error
		if action == "disable" {
			err = clockoligit.DisableAI()
		}
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		status, err := clockoligit.AIStatus()
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		if json.NewEncoder(out).Encode(publicAIStatus(status)) != nil {
			return 1
		}
		return 0
	}
	switch action {
	case "plan":
		if _, err := agentrecord.CanonicalDate(0, *zone); err != nil {
			fmt.Fprintln(diag, "Set --timezone to the IANA timezone used by your Clockoli calendar.")
			return 2
		}
	case "verify", "flush":
		if *zone != "" {
			return 2
		}
	default:
		return 2
	}
	path, err := attributionConsentPath()
	if err != nil {
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var report aiResult
	if action == "flush" {
		settings, err := clockoligit.AIStatus()
		if err != nil || !settings.Enabled {
			fmt.Fprintln(diag, "Start Clockoli before flushing Git AI output.")
			return 1
		}
		*zone = settings.Timezone
	}
	started := time.Now()
	status, err := clockoligit.RunAI(ctx, action, "", func(snapshot clockolitime.TransportSnapshot, existing clockoligit.AITree) (clockoligit.AIChanges, error) {
		if action == "verify" {
			var e error
			report, e = aiReadBack(existing.Files)
			return clockoligit.AIChanges{}, e
		}
		return prepareAIPublication(ctx, filepath.Dir(path), *zone, snapshot, existing, &report)
	})
	report.TotalMS = time.Since(started).Milliseconds()
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	if json.NewEncoder(out).Encode(map[string]any{"publication": publicAIStatus(status), "report": report}) != nil {
		return 1
	}
	return 0
}

func publicAIStatus(s clockoligit.AIOutput) clockoligit.AIOutput {
	s.Known, s.PendingTree = nil, nil
	s.PendingCommit, s.LedgerRevision = "", ""
	return s
}

func shouldPublishBackgroundAI(code int, d *dailyRun) bool {
	if d.InputSource != "git" || d.Started == 0 {
		return false
	}
	// RunAI independently revalidates the authorized Git scope and the
	// confirmed ledger. A failed semantic pass does not undo collection.
	return code == 0 && (d.Phase == "collected" || d.Phase == "ready" || d.Phase == "partial") ||
		d.Reason == "export_unavailable" && d.Matching >= d.Started ||
		d.Collection >= d.Started && (d.Reason == "semantic_pass_failed" || d.Reason == "semantic_model_unavailable")
}

func flushBackgroundAI(root string, diag io.Writer, op *syncOperation) *int {
	status, err := clockoligit.AIStatus()
	if err != nil || !status.Enabled {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	store, err := activitystore.OpenExisting(ctx, activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		return nil
	}
	revision, err := store.GitWorkRevision(ctx)
	store.Close()
	if err != nil {
		revision = ""
	}
	if revision != "" {
		revision += ":" + clockoligit.ShadowHealth(time.Now()).Head
	}
	var count *int
	next, err := clockoligit.RunAI(ctx, "flush", revision, func(snapshot clockolitime.TransportSnapshot, existing clockoligit.AITree) (clockoligit.AIChanges, error) {
		changes, err := prepareAIPublication(ctx, root, status.Timezone, snapshot, existing, nil)
		if err == nil {
			total := len(existing.Records) + changes.Created - changes.Removed
			count = &total
		}
		return changes, err
	})
	if op != nil {
		if err == nil && next.LastSuccess != nil && next.LastCommit != status.LastCommit {
			op.Published = next.LastSuccess.UnixMilli()
			op.GitRecordsWritten = next.Created + next.Updated + next.Removed
		}
		if err != nil && op.Warnings == "" {
			op.Warnings = "git_publication_deferred"
		}
	}
	if err != nil && next.LastError != status.LastError {
		fmt.Fprintln(diag, "Git AI publication deferred; local collection retained; scheduled retry")
	}
	if next.UnprovenAssignments != status.UnprovenAssignments || next.DeferredMeasurements != status.DeferredMeasurements {
		fmt.Fprintf(diag, "Git AI reconciliation: unproven_assignments=%d deferred_measurements=%d; independent records eligible for publication\n",
			next.UnprovenAssignments, next.DeferredMeasurements)
	}
	if err != nil || !next.PendingKnown || next.Pending != 0 {
		return nil
	}
	return count
}

type aiProjection struct {
	Coverage           activitystore.PublicationWork
	Records            map[string]agentrecord.Record
	Reasoning          map[string]*activitystore.NativeReasoning
	RetainedEffort     map[string]activitystore.NativeReasoning
	Measurements       map[string]agentrecord.Measurement
	SessionModelParts  map[string]string
	Unrelated          map[string]bool
	Rejected           map[string][]agentrecord.Task
	Assigned           map[string][]agentrecord.Task
	ValidTasks         map[agentrecord.Task]bool
	Excluded, Deferred int
	Local              activitystore.NativeWork
	LocalTasks         map[string]*activitystore.NativeWork
}

func aiFromLedger(s *activitystore.Store, scope string, snapshot clockolitime.TransportSnapshot, work activitystore.PublicationWork, zone string) (aiProjection, error) {
	p := aiProjection{Records: map[string]agentrecord.Record{}, Measurements: map[string]agentrecord.Measurement{}, Unrelated: map[string]bool{}, Rejected: map[string][]agentrecord.Task{}, Assigned: map[string][]agentrecord.Task{}, ValidTasks: map[agentrecord.Task]bool{}, Excluded: work.Excluded, Local: work.Total, Coverage: work}
	p.SessionModelParts = map[string]string{}
	p.Reasoning = map[string]*activitystore.NativeReasoning{}
	resolve := map[string]agentrecord.Task{}
	for _, row := range snapshot.Snapshot.Records {
		id := s.ScopedID("clockoli-time-task", scope, row.TaskKind, row.TaskID)
		task := agentrecord.Task{Kind: row.TaskKind, ID: row.TaskID, URL: row.URL}
		if !task.Valid() {
			continue
		}
		if previous, ok := resolve[id]; ok && previous != task {
			return p, errors.New("ambiguous Git AI task identity")
		}
		resolve[id] = task
		p.ValidTasks[task] = true
	}
	p.LocalTasks = map[string]*activitystore.NativeWork{}
	for id, summary := range work.Tasks {
		if task, ok := resolve[id]; ok {
			p.LocalTasks[task.Kind+":"+task.ID] = summary
		}
	}
	sourceKey := func(ev string) string { return "ar1_" + s.ScopedID("git-ai-request-v1", scope, work.Sessions[ev], ev) }
	for ev, req := range work.Requests {
		var tasks []agentrecord.Task
		for id := range req.Tasks {
			if task, ok := resolve[id]; ok {
				tasks = append(tasks, task)
			}
		}
		if len(tasks) != len(req.Tasks) || len(tasks) == 0 {
			p.Deferred++
			continue
		}
		slices.SortFunc(tasks, agentrecord.TaskOrder)
		date, err := agentrecord.CanonicalDate(req.Observed, zone)
		if err != nil {
			return p, err
		}
		key := sourceKey(ev)
		if req.Reasoning != nil {
			p.Reasoning[key] = req.Reasoning
		}
		p.Records[key] = agentrecord.Record{Version: 1, SourceKey: key, Agent: req.Agent, PrimaryModel: req.PrimaryModel, ParentUsagePending: req.ParentUsagePending, Date: date, Timezone: zone, ObservedMS: req.Observed, Tasks: tasks}
	}
	for ev := range work.Unrelated {
		p.Unrelated[sourceKey(ev)] = true
	}
	for ev, ids := range work.Rejected {
		for _, id := range ids {
			if t, ok := resolve[id]; ok {
				p.Rejected[sourceKey(ev)] = append(p.Rejected[sourceKey(ev)], t)
			}
		}
	}
	for ev, ids := range work.Assigned {
		key := sourceKey(ev)
		p.Assigned[key] = []agentrecord.Task{}
		for _, id := range ids {
			if task, ok := resolve[id]; ok && !slices.Contains(p.Rejected[key], task) {
				p.Assigned[key] = append(p.Assigned[key], task)
			}
		}
		slices.SortFunc(p.Assigned[key], agentrecord.TaskOrder)
	}
	names := [6]string{agentrecord.Input, agentrecord.Cached, agentrecord.CacheWrite, agentrecord.Output, "", agentrecord.Total}
	for identity, row := range work.Measurements {
		m := agentrecord.Measurement{Key: "ar1_" + s.ScopedID("git-ai-measurement-v1", scope, identity[0], identity[1]), Kind: row.Kind, Basis: row.Basis, AtMS: row.At, Model: row.Model, Reasoning: row.Reasoning, Metrics: map[string]agentrecord.Metric{}}
		if row.SessionGroup != "" {
			anchor := "ar1_" + s.ScopedID("git-ai-measurement-v1", scope, identity[0], row.SessionGroup)
			m.Key = sessionModelKey(anchor, m.Model)
			p.SessionModelParts[m.Key] = anchor
		}
		for ev := range row.Requests {
			q := sourceKey(ev)
			if _, ok := p.Records[q]; ok {
				m.Requests = append(m.Requests, q)
			}
		}
		if len(m.Requests) != len(row.Requests) || len(m.Requests) == 0 {
			continue
		}
		for id := range row.Tasks {
			if t, ok := resolve[id]; ok {
				m.Tasks = append(m.Tasks, t)
			}
		}
		if len(m.Tasks) != len(row.Tasks) || len(m.Tasks) == 0 {
			continue
		}
		slices.Sort(m.Requests)
		slices.SortFunc(m.Tasks, agentrecord.TaskOrder)
		if row.Duration != nil {
			start := row.At - *row.Duration
			m.StartMS = &start
			m.Metrics[agentrecord.Execution] = agentrecord.NewMetric(agentrecord.Execution, *row.Duration)
		}
		for i, v := range row.Counters {
			if v != nil && names[i] != "" {
				m.Metrics[names[i]] = agentrecord.NewMetric(names[i], *v)
			}
		}
		if len(m.Metrics) == 0 && m.Kind != "operation" {
			continue
		}
		p.Measurements[m.Key] = m
	}
	p.RetainedEffort = map[string]activitystore.NativeReasoning{}
	conflicts := map[string]bool{}
	for _, row := range work.RetainedReasoning {
		var key string
		if row.Kind == "request" {
			if row.Session == "" {
				continue
			}
			key = "ar1_" + s.ScopedID("git-ai-request-v1", scope, row.Session, row.Identity)
		} else {
			key = "ar1_" + s.ScopedID("git-ai-measurement-v1", scope, row.Kind, row.Identity)
		}
		if old, ok := p.RetainedEffort[key]; ok && old != row {
			conflicts[key] = true
		}
		p.RetainedEffort[key] = row
	}
	for key := range conflicts {
		delete(p.RetainedEffort, key)
	}

	return p, nil
}

func prepareAIPublication(ctx context.Context, root, zone string, snapshot clockolitime.TransportSnapshot, existing clockoligit.AITree, report *aiResult) (clockoligit.AIChanges, error) {
	if snapshot.Snapshot.Completeness != clockolitime.Complete || snapshot.LedgerDestination() == "" || len(snapshot.Actors) != 1 {
		return clockoligit.AIChanges{}, errors.New("Git AI publication requires a complete authorized scope")
	}
	s, e := activitystore.OpenExisting(ctx, activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if e != nil {
		return clockoligit.AIChanges{}, errors.New("private activity ledger unavailable")
	}
	defer s.Close()
	actor := snapshot.Actors[0]
	scope := s.ScopedID("clockoli-time-scope", snapshot.LedgerDestination(), snapshot.Repository.StorageLogin, actor.Kind, actor.ID)
	now := time.Now().UTC()
	if report != nil {
		start := time.Now()
		if _, err := s.GitWorkRevision(ctx); err != nil {
			return clockoligit.AIChanges{}, fmt.Errorf("unable to verify Git AI change detection: %w", err)
		}
		report.RevisionMS = time.Since(start).Milliseconds()
	}
	start := time.Now()
	work, e := s.GitPublicationWork(ctx, scope, now.UnixMilli())
	if e != nil {
		return clockoligit.AIChanges{}, fmt.Errorf("unable to read confirmed Git AI work: %w", e)
	}
	p, e := aiFromLedger(s, scope, snapshot, work, zone)
	if e != nil {
		return clockoligit.AIChanges{}, e
	}
	if report != nil {
		report.LedgerMS = time.Since(start).Milliseconds()
	}
	return mergeAI(existing, p, now, report)
}

func equalAI(a, b agentrecord.Record) bool {
	a.UpdatedMS, b.UpdatedMS = 0, 0
	return reflect.DeepEqual(a, b)
}

// Model parts use the counter's existing opaque key as their namespace.
// This allows a verified replacement to retire old parts with no wire-format change.
func sessionModelKey(anchor, model string) string {
	return fmt.Sprintf("ar1_%x", sha256.Sum256([]byte("clockoli:session-model-usage:v1\x00"+anchor+"\x00"+model)))
}

func mergeAI(existing clockoligit.AITree, p aiProjection, now time.Time, report *aiResult) (clockoligit.AIChanges, error) {
	changes := clockoligit.AIChanges{Files: map[string][]byte{}, DeferredMeasurements: p.Coverage.DeferredResources, UnprovenAssignments: p.Coverage.Exclusions["assignment_without_current_proof"]}
	previous := map[string]agentrecord.Record{}
	records := make(map[string]agentrecord.Record, len(p.Records)+len(existing.Records))
	for key, record := range p.Records {
		candidate := record
		id, err := agentrecord.StableULID(record.ObservedMS, key)
		candidate.ID, candidate.CreatedMS, candidate.UpdatedMS = id, record.ObservedMS, record.ObservedMS
		if err != nil || candidate.Validate() != nil || candidate.SourceKey != key {
			changes.UnprovenAssignments++
			continue
		}
		records[key] = record
	}
	measures := make(map[string]agentrecord.Measurement, len(p.Measurements))
	for key, m := range p.Measurements {
		if m.Basis == "background-tool" {
			continue
		}
		if len(m.Requests) == 0 {
			changes.DeferredMeasurements++
			continue
		}
		probe, ok := records[m.Requests[0]]
		if !ok {
			changes.DeferredMeasurements++
			continue
		}
		probe.ID, _ = agentrecord.StableULID(probe.ObservedMS, probe.SourceKey)
		probe.CreatedMS, probe.UpdatedMS = probe.ObservedMS, probe.ObservedMS
		probe.Measurements = []agentrecord.Measurement{m}
		safe := probe.Validate() == nil && key == m.Key
		for _, request := range m.Requests {
			record, exists := records[request]
			safe = safe && exists && record.Agent == probe.Agent
		}
		for _, task := range m.Tasks {
			present := false
			for _, request := range m.Requests {
				present = present || slices.Contains(records[request].Tasks, task)
			}
			safe = safe && present
		}
		if !safe {
			changes.DeferredMeasurements++
			continue
		}
		m.Metrics = maps.Clone(m.Metrics)
		measures[key] = m
	}
	// A partial model breakdown cannot replace a verified session total.
	invalidGroups := map[string]bool{}
	for key, group := range p.SessionModelParts {
		_, part := measures[key]
		_, anchor := measures[group]
		if !part || !anchor {
			invalidGroups[group] = true
		}
	}
	for key := range measures {
		if invalidGroups[key] || invalidGroups[p.SessionModelParts[key]] {
			delete(measures, key)
		}
	}
	verifiedMeasurements := maps.Clone(measures)
	for _, old := range existing.Records {
		previous[old.SourceKey] = old
		if p.Unrelated[old.SourceKey] {
			continue
		}
		if newRecord, ok := records[old.SourceKey]; ok {
			// A known identity keeps its partition rule even across a machine
			// timezone change. A corrected task or duration cannot move it.
			newRecord.ID, newRecord.CreatedMS, newRecord.UpdatedMS = old.ID, old.CreatedMS, old.UpdatedMS
			newRecord.Date, newRecord.Timezone, newRecord.ObservedMS = old.Date, old.Timezone, old.ObservedMS
			for _, task := range old.Tasks {
				if aiTaskStillConfirmed(p, old.SourceKey, task) && !slices.Contains(newRecord.Tasks, task) {
					newRecord.Tasks = append(newRecord.Tasks, task)
				}
			}
			slices.SortFunc(newRecord.Tasks, agentrecord.TaskOrder)
			records[old.SourceKey] = newRecord
		} else {
			retained := old
			if decided, ok := p.Assigned[old.SourceKey]; ok {
				retained.Tasks = decided
			} else {
				retained.Tasks = slices.DeleteFunc(slices.Clone(old.Tasks), func(t agentrecord.Task) bool {
					return !aiTaskStillConfirmed(p, old.SourceKey, t)
				})
			}
			if len(retained.Tasks) > 0 {
				records[old.SourceKey] = retained
			}
		}
	}
	for key := range p.Unrelated {
		delete(records, key)
	}
	// An anchored response can stand in for an unallocated bill. Keep a
	// previously verified whole counter and its model parts if available.
	for _, old := range existing.Records {
		for _, m := range old.Measurements {
			current, ok := measures[m.Key]
			if !ok || m.Kind != "session_usage" || current.Kind != m.Kind {
				continue
			}
			_, oldTotal := m.Metrics[agentrecord.Total]
			_, oldInput := m.Metrics[agentrecord.Input]
			_, currentInput := current.Metrics[agentrecord.Input]
			if oldTotal && oldInput && !currentInput && current.Basis == "hermes-session-snapshot" {
				delete(measures, m.Key)
				delete(verifiedMeasurements, m.Key)
			}
		}
	}
	// A current native counter replaces all older parts belonging to that
	// counter, including when the available proof no longer supports a split.
	oldModels := map[string]bool{}
	for _, old := range existing.Records {
		for _, m := range old.Measurements {
			if m.Kind == "session_usage" {
				oldModels[m.Model] = true
			}
		}
	}
	supersededParts := map[string]bool{}
	for key, m := range verifiedMeasurements {
		if m.Kind == "session_usage" && p.SessionModelParts[key] == "" {
			for model := range oldModels {
				supersededParts[sessionModelKey(key, model)] = true
			}
		}
	}
	for _, old := range existing.Records {
		for _, m := range old.Measurements {
			if m.Basis == "background-tool" {
				continue
			}
			lawful := true
			for _, q := range m.Requests {
				if _, ok := records[q]; !ok {
					lawful = false
					break
				}
			}
			for _, task := range m.Tasks {
				found := false
				for _, q := range m.Requests {
					found = found || slices.Contains(records[q].Tasks, task)
				}
				lawful = lawful && found
			}
			current, ok := measures[m.Key]
			if !ok {
				if supersededParts[m.Key] {
					continue
				}
				// A single-request measurement may follow a newly confirmed
				// assignment when a partial resource pass did not read it.
				if !lawful && len(m.Requests) == 1 && m.Kind != "session_usage" {
					q := m.Requests[0]
					_, measured := p.Records[q]
					_, decided := p.Assigned[q]
					if (measured || decided) && len(records[q].Tasks) > 0 {
						m.Tasks, lawful = records[q].Tasks, true
					}
				}
				if lawful && !aiMeasurementSuperseded(m, verifiedMeasurements) {
					if evidence, ok := p.RetainedEffort[m.Key]; ok && evidence.Kind == m.Kind && evidence.Model == m.Model && (evidence.At == 0 || evidence.At == m.AtMS) {
						m.Reasoning = &evidence.Config
					}
					measures[m.Key] = m
				}
				continue
			}
			// A later verified value replaces the old category, even downwards.
			// Absence of a category is not a verified deletion.
			if lawful && current.Kind == m.Kind {
				for _, task := range m.Tasks {
					for _, q := range current.Requests {
						if slices.Contains(records[q].Tasks, task) && !slices.Contains(current.Tasks, task) {
							current.Tasks = append(current.Tasks, task)
						}
					}
				}
				slices.SortFunc(current.Tasks, agentrecord.TaskOrder)
				for name, metric := range m.Metrics {
					if _, ok := current.Metrics[name]; !ok {
						current.Metrics[name] = metric
						if name == agentrecord.Execution {
							current.StartMS = m.StartMS
							current.AtMS = m.AtMS
						}
					}
				}
				measures[m.Key] = current
			}
		}
	}
	for key, r := range records {
		r.Measurements = nil
		r.StartMS, r.EndMS = nil, nil
		records[key] = r
	}
	for _, m := range measures {
		ok := true
		for _, q := range m.Requests {
			if _, present := records[q]; !present {
				ok = false
				break
			}
		}
		if !ok || len(m.Requests) == 0 {
			continue
		}
		// Missing metrics have one canonical representation. An empty map
		// is omitted on the wire and decoded as nil, so keep that form for
		// equality checks before advancing the modification timestamp.
		if _, ok := m.Metrics[agentrecord.Reasoning]; ok {
			m.Metrics = maps.Clone(m.Metrics)
			delete(m.Metrics, agentrecord.Reasoning)
		}
		if len(m.Metrics) == 0 {
			if m.Kind != "operation" {
				continue
			}
			m.Metrics = nil
		}
		owner := m.Requests[0]
		r := records[owner]
		r.Measurements = append(r.Measurements, m)
		records[owner] = r
		if m.Kind == "operation" && m.StartMS != nil {
			for _, q := range m.Requests {
				r := records[q]
				if r.StartMS == nil || *m.StartMS < *r.StartMS {
					r.StartMS = m.StartMS
				}
				if r.EndMS == nil || m.AtMS > *r.EndMS {
					end := m.AtMS
					r.EndMS = &end
				}
				records[q] = r
			}
		}
	}
	all := make([]agentrecord.Record, 0, len(records))
	dirtyDays := map[string]bool{}
	for key, r := range records {
		if r.PrimaryModel == "" {
			r.PrimaryModel = primaryModelFromMainResponses(r)
		}
		if c := p.Reasoning[key]; c != nil && c.Model == r.PrimaryModel {
			r.PrimaryReasoning = &c.Config
		}
		slices.SortFunc(r.Measurements, func(a, b agentrecord.Measurement) int { return strings.Compare(a.Key, b.Key) })
		old, exists := previous[key]
		if evidence, ok := p.RetainedEffort[key]; exists && ok && evidence.Kind == "request" && evidence.Model == r.PrimaryModel && r.PrimaryReasoning == nil {
			r.PrimaryReasoning = &evidence.Config
		}
		if !exists {
			id, e := agentrecord.StableULID(r.ObservedMS, r.SourceKey)
			if e != nil {
				return changes, e
			}
			r.ID, r.CreatedMS, r.UpdatedMS = id, r.ObservedMS, now.UnixMilli()
			changes.Created++
			dirtyDays[r.Date] = true
		} else if !equalAI(old, r) {
			r.UpdatedMS = max(now.UnixMilli(), old.UpdatedMS+1)
			changes.Updated++
			dirtyDays[old.Date], dirtyDays[r.Date] = true, true
		}
		all = append(all, r)
	}
	for key, old := range previous {
		if _, ok := records[key]; !ok {
			changes.Removed++
			dirtyDays[old.Date] = true
		}
	}
	original := make(map[string][]byte, len(existing.Files)+len(dirtyDays))
	maps.Copy(original, existing.Files)
	for _, r := range all {
		if dirtyDays[r.Date] {
			original[agentrecord.Path(r.Date)] = nil
		}
	}
	for day := range dirtyDays {
		path := agentrecord.Path(day)
		var records []agentrecord.Record
		for _, r := range all {
			if r.Date == day {
				records = append(records, r)
			}
		}
		raw, e := agentrecord.Encode(path, records)
		if e != nil {
			return changes, e
		}
		if !bytes.Equal(raw, existing.Files[path]) {
			changes.Files[path] = raw
		}
		if len(raw) > 0 {
			original[path] = raw
		} else {
			delete(original, path)
		}
	}
	// Validate the complete assembled tree before exposing a commit plan.
	analytics, e := agentrecord.Analyze(all)
	if e != nil {
		return changes, e
	}
	changes.InitialParity = p.Deferred == 0 && changes.DeferredMeasurements == 0 && aiTotalsEqual(&analytics.Totals, &p.Local) && len(analytics.Tasks) == len(p.LocalTasks)
	for id, local := range p.LocalTasks {
		changes.InitialParity = changes.InitialParity && aiTotalsEqual(analytics.Tasks[id], local)
	}
	if report != nil || len(existing.Records) == 0 {
		result, e := aiReadBack(original)
		if e != nil {
			return changes, e
		}
		a, _ := json.Marshal(analytics)
		b, _ := json.Marshal(result.Analytics)
		if !bytes.Equal(a, b) {
			return changes, errors.New("Git AI read-back differs from the confirmed projection")
		}
		if report != nil {
			result.Excluded, result.Deferred, result.LedgerMS = p.Excluded, p.Deferred, report.LedgerMS
			result.Exclusions, result.LedgerRequests, result.LedgerSessions = p.Coverage.Exclusions, p.Coverage.RequestsSeen, p.Coverage.SessionsSeen
			result.LedgerDecisions, result.LedgerLinks = p.Coverage.DecisionRows, p.Coverage.LinksSeen
			result.RevisionMS = report.RevisionMS
			result.LocalExecution, result.LocalTokens, result.LocalElapsed = p.Local.Duration, p.Local.Tokens, p.Local.Elapsed
			result.LocalParity = changes.InitialParity
			*report = result
		}
	}
	return changes, nil
}

// The publisher can recover context from verified main-agent receipts even
// when the original journal is no longer retained. Use one closed, directly
// owned operation with an internally consistent response set.
func primaryModelFromMainResponses(r agentrecord.Record) string {
	var operationBasis, responseBasis string
	switch r.Agent {
	case "codex":
		operationBasis, responseBasis = "native-turn", "native-response"
	case "claude":
		operationBasis, responseBasis = "event-turn", "event-turn"
	default:
		return ""
	}
	var operation *agentrecord.Measurement
	var responses []agentrecord.Measurement
	for i := range r.Measurements {
		m := &r.Measurements[i]
		switch m.Kind {
		case "operation":
			if operation != nil || len(m.Requests) != 1 || m.Requests[0] != r.SourceKey || m.StartMS == nil ||
				m.Basis != operationBasis && !(r.Agent == "codex" && m.Basis == "event-turn") {
				return ""
			}
			operation = m
		case "usage":
			if len(m.Requests) != 1 || m.Requests[0] != r.SourceKey || m.Basis != responseBasis || !agentrecord.ValidModel(m.Model) {
				return ""
			}
			responses = append(responses, *m)
		}
	}
	if operation == nil || len(responses) == 0 {
		return ""
	}
	model := responses[0].Model
	if operation.Model != "" && operation.Model != model {
		return ""
	}
	for _, response := range responses {
		if response.AtMS < *operation.StartMS || response.AtMS > operation.AtMS || response.Model != model {
			return ""
		}
	}
	return model
}

func aiTaskStillConfirmed(p aiProjection, key string, task agentrecord.Task) bool {
	if !p.ValidTasks[task] || slices.Contains(p.Rejected[key], task) {
		return false
	}
	decided, ok := p.Assigned[key]
	return !ok || slices.Contains(decided, task)
}

// A newly verified boundary can change the ledger operation handle because
// it contains the original start time. Native parent spans do not overlap
// each other within one request. Worker operations have their own identities
// and can overlap, so they can only be corrected by the same stable key.
func aiMeasurementSuperseded(old agentrecord.Measurement, current map[string]agentrecord.Measurement) bool {
	for _, fresh := range current {
		if fresh.Kind != old.Kind || !aiMeasurementSameRequests(old, fresh) {
			continue
		}
		if old.Kind == "usage" && old.Basis == "native-counter" && fresh.Basis == "native-response" && old.AtMS == fresh.AtMS {
			return true
		}
		if old.Kind == "operation" && old.StartMS != nil && fresh.StartMS != nil &&
			*old.StartMS < fresh.AtMS && *fresh.StartMS < old.AtMS && aiParentBasis(old.Basis) && aiParentBasis(fresh.Basis) {
			return true
		}
	}
	return false
}

func aiMeasurementSameRequests(old, fresh agentrecord.Measurement) bool {
	if slices.Equal(old.Requests, fresh.Requests) {
		return true
	}
	// A newly verified shared turn can extend a previously published
	// single-request measurement without creating a second physical one.
	return len(old.Requests) == 1 && len(fresh.Requests) > 1 && slices.Contains(fresh.Requests, old.Requests[0]) &&
		(fresh.Basis == "shared-turn" || fresh.Basis == "native-response")
}

func aiParentBasis(basis string) bool {
	switch basis {
	case "native-turn", "event-turn", "shared-turn", "derived-parent", "derived-prefix":
		return true
	}
	return false
}
func aiMetricEquals(metrics map[string]int64, key string, local *int64) bool {
	v, ok := metrics[key]
	return local == nil && !ok || local != nil && ok && v == *local
}
func aiTotalsEqual(t *agentrecord.Totals, n *activitystore.NativeWork) bool {
	if t == nil || t.Requests != n.Requests || n.Elapsed != nil && t.ElapsedMS != *n.Elapsed || n.Elapsed == nil && t.ElapsedMS != 0 {
		return false
	}
	for key, n := range map[string]*int64{agentrecord.Execution: n.Duration, agentrecord.Total: n.Tokens, agentrecord.Input: n.Input,
		agentrecord.Cached: n.Cached, agentrecord.CacheWrite: n.CacheWrite, agentrecord.Output: n.Output} {
		if !aiMetricEquals(t.Metrics, key, n) {
			return false
		}
	}
	return true
}
func aiReadBack(files map[string][]byte) (aiResult, error) {
	var result aiResult
	result.FileBytes = map[string]int{}
	var records []agentrecord.Record
	for path, raw := range files {
		rows, e := agentrecord.Decode(path, raw)
		if e != nil {
			return result, e
		}
		for i, line := range bytes.Split(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\n'}) {
			if len(line)+1 <= result.MaxBytes {
				continue
			}
			result.MaxBytes = len(line) + 1
			var sample struct {
				Measurements json.RawMessage `json:"measurements"`
			}
			_ = json.Unmarshal(line, &sample)
			result.LargestMeasurementBytes = len(sample.Measurements)
			result.LargestMeasurementKinds = map[string]int{}
			for _, m := range rows[i].Measurements {
				result.LargestMeasurementKinds[m.Kind]++
			}
		}
		records = append(records, rows...)
		result.FileBytes[path] = len(raw)
		result.Bytes += len(raw)
	}
	var e error
	result.Analytics, e = agentrecord.Analyze(records)
	result.Files = len(files)
	result.PrivacyValidated = e == nil
	if len(records) > 0 {
		result.AverageBytes = float64(result.Bytes) / float64(len(records))
	}
	return result, e
}
