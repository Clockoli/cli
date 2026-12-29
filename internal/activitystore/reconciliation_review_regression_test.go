//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func reviewCandidateSetFixture(t *testing.T) (*Store, Options, string, ReconciliationCandidateSet, clockolitime.Record) {
	t.Helper()
	s, opts, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) == 0 {
		t.Fatalf("scope: %v", err)
	}
	scope := queue[0].ScopeID
	task := s.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic task"}, 0); err != nil {
		t.Fatal(err)
	}
	cursor, complete, err := s.Cursor(ctx, source)
	if err != nil || !complete {
		t.Fatalf("source cursor: %v", err)
	}
	d := ReconciliationDecision{ID: s.ScopedID("review-decision", "one"), EvidenceID: b.Observations[0].ID, ContextID: s.ScopedID("review-context", "one"), TaskID: task, CandidateID: s.ScopedID("review-candidate", "one"), CandidateSetID: s.ScopedID("review-set", "one"), ModelID: "test", PromptVersion: "v1", AlgorithmVersion: "v1", TaskRevision: 1, ScopeID: scope, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "unknown", Outcome: "abstained"}
	p := candidateSetForTest(d, 0, d)
	return s, opts, source, p, record
}

func TestCandidateSetRejectsUnchangedPartialScope(t *testing.T) {
	s, _, _, p, record := reviewCandidateSetFixture(t)
	ctx := context.Background()
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Partial, record)); err != nil {
		t.Fatal(err)
	}
	if revision, complete, err := s.TimeScopeRevision(ctx, p.ScopeID); err != nil || revision != p.ScopeRevision || complete {
		t.Fatalf("expected unchanged but partial scope: revision=%d complete=%t err=%v", revision, complete, err)
	}
	if err := s.PublishReconciliationCandidateSet(ctx, p); !errors.Is(err, ErrConflict) {
		t.Fatalf("partial scope accepted publication: %v", err)
	}
	if rows, more, err := s.ListReconciliationDecisions(ctx, p.ScopeID, 10); err != nil || more || len(rows) != 0 {
		t.Fatalf("partial scope returned current decisions: rows=%d more=%t err=%v", len(rows), more, err)
	}
}

func TestCandidateSetUnchangedVersionAndEmptySetDoNotWrite(t *testing.T) {
	s, _, _, p, _ := reviewCandidateSetFixture(t)
	ctx := context.Background()
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_unchanged_decision_delete BEFORE DELETE ON reconciliation_decisions BEGIN SELECT RAISE(FAIL,'unchanged decision deleted'); END`); err != nil {
		t.Fatal(err)
	}
	p.ExpectedVersion = 1
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatalf("identical publication rewrote decisions: %v", err)
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, p); err != nil || version != 1 {
		t.Fatalf("unchanged publication version: %d %v", version, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_unchanged_decision_delete`); err != nil {
		t.Fatal(err)
	}
	empty := p
	empty.CandidateSetID = s.ScopedID("review-set", "empty")
	empty.ContextID = s.ScopedID("review-context", "empty")
	empty.Decisions = nil
	if err := s.PublishReconciliationCandidateSet(ctx, empty); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_unchanged_publication_update BEFORE UPDATE ON reconciliation_publications BEGIN SELECT RAISE(FAIL,'unchanged publication updated'); END`); err != nil {
		t.Fatal(err)
	}
	empty.ExpectedVersion = 2
	if err := s.PublishReconciliationCandidateSet(ctx, empty); err != nil {
		t.Fatalf("identical empty publication rewrote version: %v", err)
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, empty); err != nil || version != 2 {
		t.Fatalf("unchanged empty publication version: %d %v", version, err)
	}
}

func TestCandidateSetTransientMissingSourceRetainsDecisions(t *testing.T) {
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	ctx := context.Background()
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"missing", "complete"} {
		if _, err := s.db.ExecContext(ctx, `UPDATE sources SET status=? WHERE source_id=?`, status, source); err != nil {
			t.Fatal(err)
		}
		var stored int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE id=?`, p.Decisions[0].ID).Scan(&stored); err != nil || stored != 1 {
			t.Fatalf("status %s discarded published decision: stored=%d err=%v", status, stored, err)
		}
		rows, more, err := s.ListReconciliationDecisions(ctx, p.ScopeID, 10)
		want := 1
		if status == "missing" {
			want = 0
		}
		if err != nil || more || len(rows) != want {
			t.Fatalf("status %s exposed wrong current rows: %d more=%t err=%v", status, len(rows), more, err)
		}
	}
}

func TestCandidateSetV15SourceTriggerUpgrade(t *testing.T) {
	s, opts, source, p, _ := reviewCandidateSetFixture(t)
	ctx := context.Background()
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`DROP TRIGGER reconciliation_source_changed`,
		`CREATE TRIGGER reconciliation_source_changed AFTER UPDATE OF status ON sources BEGIN DELETE FROM reconciliation_decisions WHERE source_id=old.source_id; END`,
		`PRAGMA user_version=15`,
	} {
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
		t.Fatalf("read-only old schema: %v", err)
	}
	upgraded, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if _, err := upgraded.db.ExecContext(ctx, `UPDATE sources SET status='missing' WHERE source_id=?`, source); err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := upgraded.db.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE id=?`, p.Decisions[0].ID).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("upgrade discarded published decision: stored=%d err=%v", stored, err)
	}
}
