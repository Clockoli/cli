//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestReconciliationMigrationRestartAndDecisionCAS(t *testing.T) {
	s, opts, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	scope := importScope()
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	invalidations, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(invalidations) != 1 {
		t.Fatalf("queue: %+v %v", invalidations, err)
	}
	task := s.ScopedID("clockoli-time-task", invalidations[0].ScopeID, record.TaskKind, record.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "initial"}, 0); err != nil {
		t.Fatal(err)
	}
	contextID := s.ScopedID("reconcile-context", "synthetic")
	evidence := batch(source).Observations[0].ID
	candidate := s.ScopedID("candidate", "one")
	if err := s.SetAttributionCandidateOverride(ctx, contextID, candidate, task); err != nil {
		t.Fatal(err)
	}
	src, _, _ := s.Cursor(ctx, source)
	d := ReconciliationDecision{ID: s.ScopedID("decision", "one"), EvidenceID: evidence, ContextID: contextID, TaskID: task, CandidateID: candidate, CandidateSetID: s.ScopedID("set", "one"), ModelID: "test-model", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: invalidations[0].ScopeID, ScopeRevision: 1, SourceID: source, SourceCursor: src, Category: "explicit", Outcome: "linked", Links: []string{task}}
	if err := s.SaveReconciliationDecision(ctx, d, invalidations[0].ID); err != nil {
		t.Fatal(err)
	}
	unsafe := d
	unsafe.Category = "person-name"
	unsafe.ID = s.ScopedID("decision", "private-category")
	if err := s.SaveReconciliationDecision(ctx, unsafe, invalidations[0].ID); err == nil {
		t.Fatal("accepted noncategorical preview evidence")
	}
	if err := s.SaveReconciliationDecision(ctx, d, invalidations[0].ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate consumption: %v", err)
	}
	if q, _ := s.ListTimeInvalidations(ctx, 10); len(q) != 0 {
		t.Fatalf("queue not consumed: %+v", q)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, ok, err := reopened.ReconciliationDecision(ctx, d)
	if err != nil || !ok || got.Outcome != "linked" || len(got.Links) != 1 || got.Links[0] != task {
		t.Fatalf("restart decision: %+v %v %v", got, ok, err)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), task) || strings.Contains(string(encoded), contextID) || strings.Contains(string(encoded), source) || strings.Contains(string(encoded), "Links") {
		t.Fatalf("private projection: %s", encoded)
	}
	manual, ok, err := reopened.AttributionDecision(ctx, AttributionPrediction{ContextID: contextID, CandidateID: candidate, ModelID: "test-model", PromptVersion: "v1", TaskRevision: 1})
	if err != nil || !ok || !manual.Manual {
		t.Fatalf("manual lost: %+v %v %v", manual, ok, err)
	}
	other := d
	other.CandidateID = reopened.ScopedID("candidate", "two")
	if _, ok, err := reopened.ReconciliationDecision(ctx, other); err != nil || ok {
		t.Fatalf("candidate scope leaked: %v %v", ok, err)
	}
	if _, err := reopened.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "changed"}, 1); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := reopened.ReconciliationDecision(ctx, d); err != nil || ok {
		t.Fatalf("changed task cache survived: %v %v", ok, err)
	}
}

func TestReconciliationObservationByIDUsesPrimaryKey(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	id := b.Observations[0].ID
	got, ok, err := s.ReconciliationObservationByID(ctx, id)
	if err != nil || !ok || got.ID != id || got.SourceID != source || got.TimestampMS != b.Observations[0].TimestampMS || got.SourceCursor != b.Source.CursorState {
		t.Fatalf("exact observation: %+v %v %v", got, ok, err)
	}
	missing, ok, err := s.ReconciliationObservationByID(ctx, s.ScopedID("missing", id))
	if err != nil || ok || missing != (ReconciliationObservation{}) {
		t.Fatalf("missing: %+v %v %v", missing, ok, err)
	}
	if _, _, err := s.ReconciliationObservationByID(ctx, "not-a-digest"); err == nil {
		t.Fatal("invalid ID accepted")
	}
	plan, err := s.db.QueryContext(ctx, `EXPLAIN QUERY PLAN `+reconciliationObservationByIDQuery, id)
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	indexed := false
	for plan.Next() {
		var step, parent, unused int
		var detail string
		if err := plan.Scan(&step, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "SEARCH o USING INDEX sqlite_autoindex_observations_1 (id=?)") {
			indexed = true
		}
		if strings.Contains(detail, "SCAN o") {
			t.Fatalf("full observation scan: %s", detail)
		}
	}
	if !indexed || plan.Err() != nil {
		t.Fatalf("no primary-key lookup: indexed=%v err=%v", indexed, plan.Err())
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sources SET status='partial' WHERE source_id=?`, source); err != nil {
		t.Fatal(err)
	}
	if row, ok, err := s.ReconciliationObservationByID(ctx, id); err != nil || ok || row != (ReconciliationObservation{}) {
		t.Fatalf("partial source exposed evidence: %+v %v %v", row, ok, err)
	}
}

func TestReconciliationFailedWritePreservesQueue(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	scope := importScope()
	r := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, r)); err != nil {
		t.Fatal(err)
	}
	q, _ := s.ListTimeInvalidations(ctx, 10)
	src, _, _ := s.Cursor(ctx, source)
	task := s.ScopedID("clockoli-time-task", q[0].ScopeID, r.TaskKind, r.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "initial"}, 0); err != nil {
		t.Fatal(err)
	}
	d := ReconciliationDecision{ID: s.ScopedID("decision", "rollback"), EvidenceID: batch(source).Observations[0].ID, ContextID: s.ScopedID("context", "rollback"), TaskID: s.ScopedID("clockoli-time-task", q[0].ScopeID, r.TaskKind, r.TaskID), CandidateID: s.ScopedID("candidate", "rollback"), CandidateSetID: s.ScopedID("set", "rollback"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: q[0].ScopeID, ScopeRevision: 1, SourceID: source, SourceCursor: src, Category: "unknown", Outcome: "abstained"}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_reconcile BEFORE DELETE ON time_invalidations BEGIN SELECT RAISE(FAIL,'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveReconciliationDecision(ctx, d, q[0].ID); err == nil {
		t.Fatal("accepted failed queue consumption")
	}
	if _, ok, err := s.ReconciliationDecision(ctx, d); err != nil || ok {
		t.Fatalf("partial publication: %v %v", ok, err)
	}
	if rows, _ := s.ListTimeInvalidations(ctx, 10); len(rows) != 1 {
		t.Fatalf("lost work: %+v", rows)
	}
}

func TestReconciliationBoundedHistoricalEvidence(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	scope := importScope()
	r := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, r)); err != nil {
		t.Fatal(err)
	}
	scopeID := s.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	obs, times, err := s.ReconciliationEvidence(ctx, scopeID, 100, 102, 10)
	if err != nil || len(obs) != 1 || len(times) != 1 || obs[0].ID != batch(source).Observations[0].ID {
		t.Fatalf("bounded evidence %+v %+v %v", obs, times, err)
	}
	obs, times, err = s.ReconciliationEvidence(ctx, scopeID, 102, 200, 10)
	if err != nil || len(obs) != 0 || len(times) != 1 {
		t.Fatalf("half open %+v %+v %v", obs, times, err)
	}
	if _, _, err = s.ReconciliationEvidence(ctx, scopeID, 100, 200, 0); err == nil {
		t.Fatal("unbounded query accepted")
	}
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("version %d %v", version, err)
	}
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN SELECT id FROM time_entries WHERE scope_id=? AND start_ms<? ORDER BY start_ms DESC,id DESC LIMIT 10`, scopeID, int64(200))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var a, b, c int
		var detail string
		if err := rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail)
	}
	if !strings.Contains(plan.String(), "idx_time_entries_scope_start") || strings.Contains(plan.String(), "USE TEMP B-TREE") {
		t.Fatalf("unbounded/sorted scan: %s", plan.String())
	}
	for _, query := range []struct{ sql, index string }{
		{`EXPLAIN QUERY PLAN SELECT id FROM time_entries WHERE scope_id=? AND end_ms>? ORDER BY end_ms,id LIMIT 10`, "idx_time_entries_scope_end"},
		{`EXPLAIN QUERY PLAN SELECT id FROM observations WHERE timestamp_ms>=? AND timestamp_ms<? ORDER BY timestamp_ms,id LIMIT 10`, "idx_observations_time"},
	} {
		var r *sql.Rows
		if query.index == "idx_observations_time" {
			r, err = s.db.Query(query.sql, int64(100), int64(102))
		} else {
			r, err = s.db.Query(query.sql, scopeID, int64(100))
		}
		if err != nil {
			t.Fatal(err)
		}
		plan.Reset()
		for r.Next() {
			var a, b, c int
			var detail string
			if err = r.Scan(&a, &b, &c, &detail); err != nil {
				r.Close()
				t.Fatal(err)
			}
			plan.WriteString(detail)
		}
		if err = r.Err(); err != nil {
			r.Close()
			t.Fatal(err)
		}
		r.Close()
		if !strings.Contains(plan.String(), query.index) || strings.Contains(plan.String(), "USE TEMP B-TREE") {
			t.Fatalf("unbounded scan %s: %s", query.index, plan.String())
		}
	}
}

func TestReconciliationV11MigrationAndRollback(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	for _, q := range []string{`DROP TABLE reconciliation_links`, `DROP TABLE reconciliation_decisions`, `DROP TABLE reconciliation_cursors`, `DROP INDEX idx_time_entries_scope_start`, `DROP INDEX idx_time_entries_scope_end`, `PRAGMA user_version=11`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	old, err := OpenExisting(ctx, opts)
	if !errors.Is(err, ErrUpgradeRequired) {
		if old != nil {
			old.Close()
		}
		t.Fatalf("read-only v11 accepted: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	var version, tables int
	if err := reopened.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("version %d %v", version, err)
	}
	if err := reopened.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('reconciliation_decisions','reconciliation_links','reconciliation_cursors','idx_time_entries_scope_start','idx_time_entries_scope_end')`).Scan(&tables); err != nil || tables != 5 {
		t.Fatalf("schema %d %v", tables, err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	broken, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE reconciliation_links`, `DROP TABLE reconciliation_decisions`, `DROP TABLE reconciliation_cursors`, `DROP INDEX idx_time_entries_scope_start`, `DROP INDEX idx_time_entries_scope_end`, `CREATE TABLE reconciliation_links (broken INTEGER)`, `PRAGMA user_version=11`} {
		if _, err := broken.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := broken.Close(); err != nil {
		t.Fatal(err)
	}
	if after, err := Open(ctx, opts); err == nil {
		after.Close()
		t.Fatal("accepted corrupted v11 migration")
	}
	check, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	if err := check.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 11 {
		t.Fatalf("rollback version %d %v", version, err)
	}
	if err := check.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='idx_time_entries_scope_start'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("rollback index %d %v", tables, err)
	}
}

func TestReconciliationInvocationSharedAndSourceInvalidation(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	a := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	b := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1ME", "https://github.com/org/repo/issues/2", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, a, b)); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(q) != 2 {
		t.Fatalf("queue %+v %v", q, err)
	}
	taskA := s.ScopedID("clockoli-time-task", q[0].ScopeID, a.TaskKind, a.TaskID)
	taskB := s.ScopedID("clockoli-time-task", q[0].ScopeID, b.TaskKind, b.TaskID)
	for _, task := range []string{taskA, taskB} {
		if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "opaque fixture"}, 0); err != nil {
			t.Fatal(err)
		}
	}
	contextID := s.ScopedID("context", "shared")
	callID := s.ScopedID("invocation", "shared")
	call := AttributionInvocation{ID: callID, ContextID: contextID, ModelID: "test", PromptVersion: "v1", InputTokens: 9, OutputTokens: 3}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	src, _, _ := s.Cursor(ctx, source)
	d := ReconciliationDecision{ID: s.ScopedID("decision", "shared-a"), EvidenceID: batch(source).Observations[0].ID, ContextID: contextID, TaskID: taskA, CandidateID: taskA, CandidateSetID: s.ScopedID("set", "shared"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: q[0].ScopeID, ScopeRevision: 1, SourceID: source, SourceCursor: src, Category: "unknown", Outcome: "linked", InvocationID: callID, Links: []string{taskA, taskB}}
	if err := s.SaveReconciliationDecision(ctx, d, q[0].ID); err != nil {
		t.Fatal(err)
	}
	d2 := d
	d2.ID = s.ScopedID("decision", "shared-b")
	d2.TaskID = taskB
	d2.CandidateID = taskB
	d2.Links = []string{taskB}
	if err := s.SaveReconciliationDecision(ctx, d2, q[1].ID); err != nil {
		t.Fatal(err)
	}
	if total, err := s.AttributionUsageTotal(ctx); err != nil || total != 12 {
		t.Fatalf("multiplied usage %d %v", total, err)
	}
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: taskB, Text: "changed relationship"}, 1); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReconciliationDecision(ctx, d); err != nil || ok {
		t.Fatalf("stale linked revision: %v %v", ok, err)
	}
	if _, ok, err := s.ReconciliationDecision(ctx, d2); err != nil || ok {
		t.Fatalf("stale primary revision: %v %v", ok, err)
	}
	next := batch(source)
	next.Expected = &src
	next.Replace = true
	next.Source.Generation = src.Generation + 1
	next.Source.Fingerprint = strings.Repeat("f", 64)
	if err := s.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ReconciliationDecision(ctx, d); err != nil || ok {
		t.Fatalf("stale source: %v %v", ok, err)
	}
}

func TestReconciliationCursorDurableCASAndRevision(t *testing.T) {
	s, opts, source := fixture(t)
	ctx := context.Background()
	evidence := batch(source)
	secondID := s.ScopedID("evidence", "two")
	evidence.Observations = append(evidence.Observations, Observation{ID: secondID, SessionID: evidence.Sessions[0].ID, TurnID: evidence.Turns[0].ID, Kind: "message", TimestampMS: 102})
	if err := s.Apply(ctx, evidence); err != nil {
		t.Fatal(err)
	}
	scope := importScope()
	a := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, a)); err != nil {
		t.Fatal(err)
	}
	id := s.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	first := ReconciliationCursor{ScopeID: id, ScopeRevision: 1, TimestampMS: 101, EvidenceID: evidence.Observations[0].ID}
	if err := s.AdvanceReconciliationCursor(ctx, nil, first); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceReconciliationCursor(ctx, nil, first); !errors.Is(err, ErrConflict) {
		t.Fatalf("double initialize %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, ok, err := reopened.ReadReconciliationCursor(ctx, id)
	if err != nil || !ok || got != first {
		t.Fatalf("restart cursor %+v %v %v", got, ok, err)
	}
	later := first
	later.TimestampMS++
	later.EvidenceID = secondID
	if err := reopened.AdvanceReconciliationCursor(ctx, &first, later); err != nil {
		t.Fatal(err)
	}
	if err := reopened.AdvanceReconciliationCursor(ctx, &first, later); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale CAS %v", err)
	}
	if err := reopened.AdvanceReconciliationCursor(ctx, &later, first); !errors.Is(err, ErrConflict) {
		t.Fatalf("regressed cursor %v", err)
	}
	b := a
	b.EndUTC = b.EndUTC.Add(time.Second)
	if err := reopened.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, b)); err != nil {
		t.Fatal(err)
	}
	if err := reopened.AdvanceReconciliationCursor(ctx, &later, later); !errors.Is(err, ErrConflict) {
		t.Fatalf("ignored scope revision %v", err)
	}
	reset := first
	reset.ScopeRevision = 2
	if err := reopened.AdvanceReconciliationCursor(ctx, &later, reset); err != nil {
		t.Fatalf("revision reset %v", err)
	}
}

func TestReconciliationBatchAtomicReplayAndReads(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	b.Observations = append(b.Observations, Observation{ID: s.ScopedID("evidence", "second"), SessionID: b.Sessions[0].ID, TurnID: b.Turns[0].ID, Kind: "message", Role: "user", TimestampMS: 101})
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	r := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, r)); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(q) == 0 {
		t.Fatalf("queue: %v %v", q, err)
	}
	scope := q[0].ScopeID
	task := s.ScopedID("clockoli-time-task", scope, r.TaskKind, r.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic"}, 0); err != nil {
		t.Fatal(err)
	}
	src, _, _ := s.Cursor(ctx, source)
	d := ReconciliationDecision{ID: s.ScopedID("decision", "first"), EvidenceID: b.Observations[0].ID, ContextID: s.ScopedID("context", "synthetic"), TaskID: task, CandidateID: task, CandidateSetID: s.ScopedID("set", "synthetic"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: scope, ScopeRevision: 1, SourceID: source, SourceCursor: src, Category: "temporal", Outcome: "linked", Links: []string{task}}
	d2 := d
	d2.ID = s.ScopedID("decision", "second")
	d2.EvidenceID = b.Observations[1].ID
	callID := s.ScopedID("invocation", "batch")
	call := AttributionInvocation{ID: callID, ContextID: d.ContextID, ModelID: d.ModelID, PromptVersion: d.PromptVersion, InputTokens: 7, OutputTokens: 3}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	d.InvocationID, d2.InvocationID = callID, callID
	bad := d2
	bad.EvidenceID = s.ScopedID("evidence", "missing")
	if err := s.PublishReconciliationBatch(ctx, scope, []ReconciliationDecision{d, bad}, q[0].ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("invalid batch: %v", err)
	}
	if rows, _ := s.ListTimeInvalidations(ctx, 10); len(rows) != len(q) {
		t.Fatalf("lost queue: %+v", rows)
	}
	if _, ok, _ := s.ReconciliationDecision(ctx, d); ok {
		t.Fatal("partial decision")
	}
	if err := s.PublishReconciliationBatch(ctx, scope, []ReconciliationDecision{d, d2}, q[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationBatch(ctx, scope, []ReconciliationDecision{d, d2}, q[0].ID); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if total, err := s.AttributionUsageTotal(ctx); err != nil || total != 10 {
		t.Fatalf("batch multiplied usage: %d %v", total, err)
	}
	conflict := d2
	conflict.Category = "semantic"
	if err := s.PublishReconciliationBatch(ctx, scope, []ReconciliationDecision{d, conflict}, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed replay: %v", err)
	}
	if err := s.PublishReconciliationBatch(ctx, "", nil, q[0].ID); err == nil {
		t.Fatalf("unscoped ack: %v", err)
	}
	listed, atLimit, err := s.ListReconciliationDecisions(ctx, scope, 1)
	if err != nil || len(listed) != 1 || !atLimit || listed[0].Outcome != "linked" || len(listed[0].Links) != 1 {
		t.Fatalf("listing: %+v %v %v", listed, atLimit, err)
	}
	rev, complete, err := s.TimeScopeRevision(ctx, scope)
	if err != nil || rev != 1 || !complete {
		t.Fatalf("scope: %d %v %v", rev, complete, err)
	}
	obs, err := s.ListReconciliationObservations(ctx, 0, "", 1)
	if err != nil || len(obs) != 1 || obs[0].SourceID != source || obs[0].SourceCursor != src {
		t.Fatalf("scan: %+v %v", obs, err)
	}
	next, err := s.ListReconciliationObservations(ctx, obs[0].TimestampMS, obs[0].ID, 1)
	if err != nil || len(next) != 1 || next[0].ID == obs[0].ID || next[0].ID <= obs[0].ID || (obs[0].Role != "user" && next[0].Role != "user") {
		t.Fatalf("keyset: %+v %v", next, err)
	}
	if _, err := s.ListReconciliationObservations(ctx, 0, "", 101); err == nil {
		t.Fatal("unbounded scan")
	}
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "changed"}, 1); err != nil {
		t.Fatal(err)
	}
	listed, atLimit, err = s.ListReconciliationDecisions(ctx, scope, 100)
	if err != nil || len(listed) != 0 || atLimit {
		t.Fatalf("stale listing: %+v %v %v", listed, atLimit, err)
	}
}

func TestReconciliationBatchEmptyScopeAndOutOfTime(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	r := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, r)); err != nil {
		t.Fatal(err)
	}
	q, _ := s.ListTimeInvalidations(ctx, 10)
	if len(q) != 1 {
		t.Fatalf("queue: %+v", q)
	}
	if err := s.PublishReconciliationBatch(ctx, s.ScopedID("scope", "wrong"), nil, q[0].ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-scope acknowledgement: %v", err)
	}
	if err := s.PublishReconciliationBatch(ctx, q[0].ScopeID, nil, q[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationBatch(ctx, q[0].ScopeID, nil, q[0].ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate empty acknowledgement: %v", err)
	}
	task := s.ScopedID("clockoli-time-task", q[0].ScopeID, r.TaskKind, r.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic"}, 0); err != nil {
		t.Fatal(err)
	}
	src, _, _ := s.Cursor(ctx, source)
	d := ReconciliationDecision{ID: s.ScopedID("decision", "out-of-time"), EvidenceID: batch(source).Observations[0].ID, ContextID: s.ScopedID("context", "out-of-time"), TaskID: task, CandidateID: task, CandidateSetID: s.ScopedID("set", "out-of-time"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: q[0].ScopeID, ScopeRevision: 1, SourceID: source, SourceCursor: src, Category: "semantic", Outcome: "linked", Links: []string{task}}
	if err := s.PublishReconciliationBatch(ctx, q[0].ScopeID, []ReconciliationDecision{d}, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationBatch(ctx, q[0].ScopeID, []ReconciliationDecision{d}, 0); err != nil {
		t.Fatalf("out-of-time replay: %v", err)
	}
	if err := s.PublishReconciliationBatch(ctx, q[0].ScopeID, []ReconciliationDecision{d, d}, 0); err == nil {
		t.Fatal("duplicate decision accepted")
	}
}
