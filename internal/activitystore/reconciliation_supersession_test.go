//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestCandidateSetVersionedSupersession(t *testing.T) {
	s, opts, source := fixture(t)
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
	if err != nil || len(q) == 0 {
		t.Fatalf("queue: %v %v", q, err)
	}
	scope := q[0].ScopeID
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(record clockolitime.Record) ReconciliationDecision {
		task := s.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
		if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic task"}, 0); err != nil {
			t.Fatal(err)
		}
		return ReconciliationDecision{ID: s.ScopedID("decision", task), EvidenceID: batch(source).Observations[0].ID, ContextID: s.ScopedID("context", "old"), TaskID: task, CandidateID: s.ScopedID("candidate", task), CandidateSetID: s.ScopedID("set", "old"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: scope, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "unknown", Outcome: "abstained"}
	}
	first, second := mk(a), mk(b)
	pub := ReconciliationCandidateSet{ScopeID: scope, EvidenceID: first.EvidenceID, AlgorithmVersion: first.AlgorithmVersion, ModelID: first.ModelID, PromptVersion: first.PromptVersion, ExpectedVersion: 0, CandidateSetID: first.CandidateSetID, ContextID: first.ContextID, SourceID: source, SourceCursor: cursor, ScopeRevision: 1, Decisions: []ReconciliationDecision{first, second}}
	if err := s.PublishReconciliationCandidateSet(ctx, pub); err != nil {
		t.Fatal(err)
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, pub); err != nil || version != 1 {
		t.Fatalf("version %d %v", version, err)
	}
	other := first
	other.ID = s.ScopedID("decision", "alternate-model")
	other.ModelID = "other-model"
	other.CandidateSetID = s.ScopedID("set", "other-model")
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(other, 0, other)); err != nil {
		t.Fatal(err)
	}
	other.AlgorithmVersion = "v2"
	other.ID = s.ScopedID("decision", "alternate-algorithm")
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(other, 0, other)); err != nil {
		t.Fatal(err)
	}
	other.PromptVersion = "v2"
	other.ID = s.ScopedID("decision", "alternate-prompt")
	if err := s.PublishReconciliationCandidateSet(ctx, candidateSetForTest(other, 0, other)); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, pub); err != nil {
		t.Fatalf("exact replay: %v", err)
	}
	manualContext := s.ScopedID("manual", scope, first.EvidenceID)
	if err := s.SetAttributionCandidateOverride(ctx, manualContext, second.CandidateID, second.TaskID); err != nil {
		t.Fatal(err)
	}
	call := AttributionInvocation{ID: s.ScopedID("invocation", "supersession"), ContextID: first.ContextID, ModelID: "test", PromptVersion: "v1", InputTokens: 7, OutputTokens: 3}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	newer := first
	newer.ID = s.ScopedID("decision", "new")
	newer.ContextID = s.ScopedID("context", "new")
	newer.CandidateSetID = s.ScopedID("set", "new")
	next := pub
	next.ExpectedVersion = 1
	next.ContextID = newer.ContextID
	next.CandidateSetID = newer.CandidateSetID
	next.Decisions = []ReconciliationDecision{newer}
	if err := s.PublishReconciliationCandidateSet(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, pub); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale replay: %v", err)
	}
	if err := s.PublishReconciliationBatch(ctx, scope, pub.Decisions, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("legacy stale replay: %v", err)
	}
	rows, more, err := s.ListReconciliationDecisions(ctx, scope, 10)
	if err != nil || more || len(rows) != 4 {
		t.Fatalf("cross-version preservation: %+v %v %v", rows, more, err)
	}
	if _, found, err := s.ReconciliationDecision(ctx, other); err != nil || !found {
		t.Fatalf("prompt/model/algorithm lost: %v %v", found, err)
	}
	if _, found, err := s.ReconciliationDecision(ctx, newer); err != nil || !found {
		t.Fatalf("superseded row missing: %v %v", found, err)
	}
	override, found, err := s.AttributionDecision(ctx, AttributionPrediction{ContextID: manualContext, CandidateID: second.CandidateID, ModelID: "test", PromptVersion: "v1", TaskRevision: 1})
	if err != nil || !found || !override.Manual {
		t.Fatalf("override lost: %+v %v %v", override, found, err)
	}
	if total, err := s.AttributionUsageTotal(ctx); err != nil || total != 10 {
		t.Fatalf("usage lost: %d %v", total, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.PublishReconciliationCandidateSet(ctx, pub); !errors.Is(err, ErrConflict) {
		t.Fatalf("restart stale replay: %v", err)
	}
	if err := reopened.PublishReconciliationCandidateSet(ctx, next); err != nil {
		t.Fatalf("restart exact replay: %v", err)
	}
}

func TestCandidateSetAtomicLargeAndEmpty(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	r := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, r)); err != nil {
		t.Fatal(err)
	}
	q, _ := s.ListTimeInvalidations(ctx, 10)
	scope := q[0].ScopeID
	task := s.ScopedID("clockoli-time-task", scope, r.TaskKind, r.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic"}, 0); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, source)
	base := ReconciliationDecision{EvidenceID: b.Observations[0].ID, ContextID: s.ScopedID("context", "large"), TaskID: task, CandidateSetID: s.ScopedID("set", "large"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: scope, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "unknown", Outcome: "abstained"}
	p := ReconciliationCandidateSet{ScopeID: scope, EvidenceID: base.EvidenceID, AlgorithmVersion: "v1", ModelID: "test", PromptVersion: "v1", ExpectedVersion: 0, CandidateSetID: base.CandidateSetID, ContextID: base.ContextID, SourceID: source, SourceCursor: cursor, ScopeRevision: 1}
	for i := 0; i < 101; i++ {
		d := base
		d.ID = s.ScopedID("decision", string(rune(i+1000)))
		d.CandidateID = s.ScopedID("candidate", string(rune(i+1000)))
		p.Decisions = append(p.Decisions, d)
	}
	bad := p
	bad.Decisions = append([]ReconciliationDecision(nil), p.Decisions...)
	bad.Decisions[100].EvidenceID = s.ScopedID("evidence", "missing")
	if err := s.PublishReconciliationCandidateSet(ctx, bad); err == nil {
		t.Fatal("accepted partial invalid set")
	}
	var before int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=?`, scope).Scan(&before); err != nil || before != 0 {
		t.Fatalf("partial set: %d %v", before, err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=?`, scope).Scan(&count); err != nil || count != 101 {
		t.Fatalf("large set: %d %v", count, err)
	}
	empty := p
	empty.ExpectedVersion = 1
	empty.ContextID = s.ScopedID("context", "empty")
	empty.CandidateSetID = s.ScopedID("set", "empty")
	empty.Decisions = nil
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER synthetic_publication_failure BEFORE UPDATE ON reconciliation_publications BEGIN SELECT RAISE(FAIL,'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, empty); err == nil {
		t.Fatal("accepted failed version write")
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, p); err != nil || version != 1 {
		t.Fatalf("failed write advanced version %d %v", version, err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=?`, scope).Scan(&count); err != nil || count != 101 {
		t.Fatalf("failed write removed rows: %d %v", count, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER synthetic_publication_failure`); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, empty); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=?`, scope).Scan(&count); err != nil || count != 0 {
		t.Fatalf("empty set retained %d %v", count, err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, p); !errors.Is(err, ErrConflict) {
		t.Fatalf("old set replay: %v", err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, empty); err != nil {
		t.Fatalf("empty replay: %v", err)
	}
	later := p
	later.ExpectedVersion = 2
	later.ContextID = s.ScopedID("context", "later")
	later.CandidateSetID = s.ScopedID("set", "later")
	later.Decisions = make([]ReconciliationDecision, len(p.Decisions))
	for i, d := range p.Decisions {
		d.ID = s.ScopedID("later-decision", d.ID)
		d.ContextID = later.ContextID
		d.CandidateSetID = later.CandidateSetID
		later.Decisions[i] = d
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER synthetic_midset_failure BEFORE INSERT ON reconciliation_decisions WHEN new.candidate_id='`+later.Decisions[100].CandidateID+`' BEGIN SELECT RAISE(FAIL,'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, later); err == nil {
		t.Fatal("accepted partial large insert")
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, p); err != nil || version != 2 {
		t.Fatalf("partial insert advanced version: %d %v", version, err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=?`, scope).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial insert retained rows: %d %v", count, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER synthetic_midset_failure`); err != nil {
		t.Fatal(err)
	}
}

func TestCandidateSetV14MigrationAndRollback(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	for _, query := range []string{`DROP INDEX idx_reconciliation_publication_rows`, `DROP TABLE reconciliation_publications`, `PRAGMA user_version=14`} {
		if _, err := s.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if old, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		if old != nil {
			old.Close()
		}
		t.Fatalf("old read-only schema: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	var version int
	if err := reopened.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("upgrade version %d %v", version, err)
	}
	planRows, err := reopened.db.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT id FROM reconciliation_decisions WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=?`, reopened.ScopedID("scope", "plan"), reopened.ScopedID("evidence", "plan"), "v1", "model", "v1")
	if err != nil {
		t.Fatal(err)
	}
	var plan strings.Builder
	for planRows.Next() {
		var a, b, c int
		var detail string
		if err := planRows.Scan(&a, &b, &c, &detail); err != nil {
			planRows.Close()
			t.Fatal(err)
		}
		plan.WriteString(detail)
	}
	if err := planRows.Err(); err != nil {
		planRows.Close()
		t.Fatal(err)
	}
	planRows.Close()
	if !strings.Contains(plan.String(), "idx_reconciliation_publication_rows") {
		t.Fatalf("unindexed candidate set removal: %s", plan.String())
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	broken, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`DROP INDEX idx_reconciliation_publication_rows`, `DROP TABLE reconciliation_publications`, `CREATE TABLE reconciliation_publications (broken INTEGER)`, `PRAGMA user_version=14`} {
		if _, err := broken.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if err := broken.Close(); err != nil {
		t.Fatal(err)
	}
	if upgraded, err := Open(ctx, opts); err == nil {
		upgraded.Close()
		t.Fatal("accepted malformed version table")
	}
	check, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	if err := check.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 14 {
		t.Fatalf("migration did not roll back: %d %v", version, err)
	}
	var indexes int
	if err := check.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='idx_reconciliation_publication_rows'`).Scan(&indexes); err != nil || indexes != 0 {
		t.Fatalf("migration index escaped rollback: %d %v", indexes, err)
	}
}
