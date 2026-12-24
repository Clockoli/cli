//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestListCurrentReconciliationPublications(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	for i := 0; i < 125; i++ {
		o := b.Observations[0]
		o.ID = s.ScopedID("synthetic-evidence", fmt.Sprint(i))
		b.Observations = append(b.Observations, o)
	}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(q) == 0 {
		t.Fatal("missing synthetic scope")
	}
	scope := q[0].ScopeID
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	key := func(evidence string) ReconciliationCandidateSet {
		return ReconciliationCandidateSet{ScopeID: scope, EvidenceID: evidence, AlgorithmVersion: "v1", ModelID: "test", PromptVersion: "v1", CandidateSetID: s.ScopedID("set", evidence), ContextID: s.ScopedID("context", evidence), SourceID: source, SourceCursor: cursor, ScopeRevision: 1}
	}
	list := func(src, sc, algorithm, model, prompt string) ([]ReconciliationPublication, error) {
		return s.ListCurrentReconciliationPublications(ctx, src, sc, algorithm, model, prompt)
	}
	if got, err := list(source, scope, "v1", "test", "v1"); err != nil || len(got) != 0 {
		t.Fatalf("initial: %d %v", len(got), err)
	}
	for _, o := range b.Observations {
		p := key(o.ID)
		if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	first := key(b.Observations[0].ID)
	first.ExpectedVersion = 1
	first.CandidateSetID = s.ScopedID("set", "second")
	first.ContextID = s.ScopedID("context", "second")
	if err := s.PublishReconciliationCandidateSet(ctx, first); err != nil {
		t.Fatal(err)
	}
	got, err := list(source, scope, "v1", "test", "v1")
	if err != nil || len(got) != len(b.Observations) {
		t.Fatalf("large empty sets: %d %v", len(got), err)
	}
	seen := make(map[string]int64, len(got))
	for _, p := range got {
		if _, ok := seen[p.EvidenceID]; ok {
			t.Fatal("duplicate evidence")
		}
		seen[p.EvidenceID] = p.Version
	}
	if seen[first.EvidenceID] != 2 || seen[b.Observations[124].ID] != 1 {
		t.Fatal("version or page readback lost")
	}
	if version, err := s.ReconciliationCandidateSetVersion(ctx, first); err != nil || version != 2 {
		t.Fatalf("version readback: %d %v", version, err)
	}
	for _, fields := range [][3]string{{"v2", "test", "v1"}, {"v1", "other", "v1"}, {"v1", "test", "v2"}} {
		p := key(b.Observations[0].ID)
		p.AlgorithmVersion = fields[0]
		p.ModelID = fields[1]
		p.PromptVersion = fields[2]
		if err := s.PublishReconciliationCandidateSet(ctx, p); err != nil {
			t.Fatal(err)
		}
		other, err := list(source, scope, fields[0], fields[1], fields[2])
		if err != nil || len(other) != 1 || other[0].Version != 1 {
			t.Fatalf("other dimensions: %d %v", len(other), err)
		}
	}
	otherSource := s.ScopedID("source", "not-this-one")
	otherBatch := batch(otherSource)
	otherBatch.Sessions[0].ID = s.ScopedID("session", "other")
	otherBatch.Turns[0].ID = s.ScopedID("turn", "other")
	otherBatch.Turns[0].SessionID = otherBatch.Sessions[0].ID
	otherBatch.Observations[0].ID = s.ScopedID("evidence", "other")
	otherBatch.Observations[0].SessionID = otherBatch.Sessions[0].ID
	otherBatch.Observations[0].TurnID = otherBatch.Turns[0].ID
	otherBatch.Usage = nil
	if err := s.Apply(ctx, otherBatch); err != nil {
		t.Fatal(err)
	}
	otherCursor, _, err := s.Cursor(ctx, otherSource)
	if err != nil {
		t.Fatal(err)
	}
	otherPublication := key(otherBatch.Observations[0].ID)
	otherPublication.SourceID = otherSource
	otherPublication.SourceCursor = otherCursor
	if err := s.PublishReconciliationCandidateSet(ctx, otherPublication); err != nil {
		t.Fatal(err)
	}
	if got, err := list(otherSource, scope, "v1", "test", "v1"); err != nil || len(got) != 1 || got[0].EvidenceID != otherPublication.EvidenceID {
		t.Fatalf("other source: %d %v", len(got), err)
	}
	if got, err := list(source, scope, "v1", "test", "v1"); err != nil || len(got) != len(b.Observations) {
		t.Fatalf("source leaked: %d %v", len(got), err)
	}
	otherScope := s.ScopedID("scope", "not-this-one")
	if _, err := s.db.ExecContext(ctx, `INSERT INTO time_scopes(id,revision,last_completeness) VALUES(?,1,'complete')`, otherScope); err != nil {
		t.Fatal(err)
	}
	if got, err := list(source, otherScope, "v1", "test", "v1"); err != nil || len(got) != 0 {
		t.Fatalf("other scope: %d %v", len(got), err)
	}
	if got, err := list(source, scope, "v2", "test", "v1"); err != nil || len(got) != 1 {
		t.Fatalf("algorithm bleed: %d %v", len(got), err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM observations WHERE id=?`, b.Observations[124].ID); err != nil {
		t.Fatal(err)
	}
	if got, err := list(source, scope, "v1", "test", "v1"); err != nil || len(got) != len(b.Observations)-1 {
		t.Fatalf("missing evidence retained: %d %v", len(got), err)
	}
	if _, err := list("raw", scope, "v1", "test", "v1"); err == nil {
		t.Fatal("unkeyed source accepted")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sources SET status='partial' WHERE source_id=?`, source); err != nil {
		t.Fatal(err)
	}
	if _, err := list(source, scope, "v1", "test", "v1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("partial source: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sources SET status='complete' WHERE source_id=?`, source); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE time_scopes SET last_completeness='partial' WHERE id=?`, scope); err != nil {
		t.Fatal(err)
	}
	if _, err := list(source, scope, "v1", "test", "v1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("partial scope: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE time_scopes SET last_completeness='complete' WHERE id=?`, scope); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO reconciliation_decisions(id,evidence_id,context_id,task_id,candidate_id,candidate_set_id,model_id,prompt_version,algorithm_version,task_revision,scope_id,scope_revision,source_id,source_generation,source_offset,source_fingerprint,source_status,source_size,source_identity,category,outcome) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, s.ScopedID("legacy", "decision"), b.Observations[125].ID, s.ScopedID("legacy", "context"), s.ScopedID("legacy", "task"), s.ScopedID("legacy", "candidate"), s.ScopedID("legacy", "set"), "legacy", "v1", "v1", 1, scope, 1, source, cursor.Generation, cursor.Offset, cursor.Fingerprint, cursor.Status, cursor.SourceSize, cursor.SourceIdentity, "unknown", "abstained"); err != nil {
		t.Fatal(err)
	}
	if got, err := list(source, scope, "v1", "legacy", "v1"); !errors.Is(err, ErrConflict) || len(got) != 0 {
		t.Fatalf("unversioned rows silently omitted: %d %v", len(got), err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE reconciliation_decisions SET model_id='test' WHERE model_id='legacy'`); err != nil {
		t.Fatal(err)
	}
	if got, err := list(source, scope, "v1", "test", "v1"); !errors.Is(err, ErrConflict) || len(got) != 0 {
		t.Fatalf("mixed unversioned and versioned rows: %d %v", len(got), err)
	}
}

func TestListCurrentReconciliationPublicationsBound(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(q) == 0 {
		t.Fatal("missing synthetic scope")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < 8193; i++ {
		id := s.ScopedID("bound-evidence", fmt.Sprint(i))
		if _, err = tx.ExecContext(ctx, `INSERT INTO observations(id,source_id,session_id,kind,timestamp_ms,role) VALUES(?,?,?,'message',101,'user')`, id, source, batch(source).Sessions[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO reconciliation_publications(scope_id,evidence_id,algorithm_version,model_id,prompt_version,version,candidate_set_id,context_id,row_count,source_id) VALUES(?,?,'v1','test','v1',1,?,?,0,?)`, q[0].ScopeID, id, s.ScopedID("bound-set", id), s.ScopedID("bound-context", id), source); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListCurrentReconciliationPublications(ctx, source, q[0].ScopeID, "v1", "test", "v1")
	if !errors.Is(err, ErrConflict) || len(got) != 0 {
		t.Fatalf("overflow returned partial result: %d %v", len(got), err)
	}
}
