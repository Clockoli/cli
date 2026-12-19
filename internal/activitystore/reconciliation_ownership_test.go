//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"
)

func TestPublicationSourceDeletionAndReturn(t *testing.T) {
	ctx := context.Background()
	s, _, source, p, _ := reviewCandidateSetFixture(t)
	d := p.Decisions[0]
	d.Category, d.Outcome, d.Links = "semantic", "linked", []string{d.TaskID}
	p.Decisions = []ReconciliationDecision{d}
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAttributionCandidateOverride(ctx, d.ContextID, d.CandidateID, d.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAttributionInvocation(ctx, AttributionInvocation{ID: s.ScopedID("usage", "one"), ContextID: d.ContextID, ModelID: d.ModelID, PromptVersion: d.PromptVersion, InputTokens: 3, OutputTokens: 2}); err != nil {
		t.Fatal(err)
	}
	check := func(version int64, retired, rows int) {
		t.Helper()
		var owner string
		var v int64
		var r, n, links, manual, usage int
		err := s.db.QueryRow(`SELECT source_id,version,retired,row_count,(SELECT count(*) FROM reconciliation_links),(SELECT count(*) FROM attribution_overrides),(SELECT count(*) FROM attribution_usage) FROM reconciliation_publications`).Scan(&owner, &v, &r, &n, &links, &manual, &usage)
		if err != nil || owner != source || v != version || r != retired || n != rows || links != rows || manual != 1 || usage != 1 {
			t.Fatalf("publication v=%d retired=%d rows=%d links=%d manual=%d usage=%d err=%v", v, r, n, links, manual, usage, err)
		}
	}
	if _, err := s.db.Exec("UPDATE sources SET status='missing'"); err != nil {
		t.Fatal(err)
	}
	check(1, 0, 1)
	if _, err := s.db.Exec("UPDATE sources SET status='complete'"); err != nil {
		t.Fatal(err)
	}
	check(1, 0, 1)
	replace := func(empty bool) {
		t.Helper()
		cursor, _, err := s.Cursor(ctx, source)
		if err != nil {
			t.Fatal(err)
		}
		b := batch(source)
		b.Expected = &cursor
		b.Replace = true
		b.Source.Generation = cursor.Generation + 1
		if empty {
			b.Observations = nil
			b.Usage = nil
		}
		if err = s.Apply(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	replace(true)
	check(2, 1, 0)
	replace(true)
	check(2, 1, 0)
	replace(false)
	check(2, 1, 0)
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	p.SourceCursor = cursor
	p.Decisions[0].SourceCursor = cursor
	p.ExpectedVersion = 1
	if err = s.PublishReconciliationCandidateSet(ctx, p); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale resurrection: %v", err)
	}
	p.ExpectedVersion = 2
	if err = s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	check(3, 0, 1)
}

func TestPublicationOwnershipMigration(t *testing.T) {
	ctx := context.Background()
	s, opts, source, p, _ := reviewCandidateSetFixture(t)
	if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP INDEX idx_reconciliation_publication_source`,
		`ALTER TABLE reconciliation_publications DROP COLUMN source_id`,
		`ALTER TABLE reconciliation_publications DROP COLUMN retired`,
		`INSERT INTO reconciliation_publications(scope_id,evidence_id,algorithm_version,model_id,prompt_version,version,candidate_set_id,context_id,row_count) SELECT scope_id,'orphan',algorithm_version,model_id,prompt_version,version,candidate_set_id,context_id,row_count FROM reconciliation_publications`,
		`PRAGMA user_version=16`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	newer, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer newer.Close()
	var n int
	if err = newer.db.QueryRow(`SELECT count(*) FROM reconciliation_publications WHERE (source_id=? AND version=1 AND retired=0 AND row_count=1) OR (source_id IS NULL AND retired=1 AND version=2 AND row_count=0)`, source).Scan(&n); err != nil || n != 2 {
		t.Fatalf("migration: %d %v", n, err)
	}
	if _, ok, err := newer.ReconciliationDecision(ctx, p.Decisions[0]); err != nil || !ok {
		t.Fatalf("lost current decision: %v", err)
	}
}
