//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestReconciliationAckCompletesEachSourceBeforeScopeQueue(t *testing.T) {
	s, _, first := fixture(t)
	ctx := context.Background()
	second := s.ScopedID("source", "hermes-synthetic")
	for _, id := range []string{first, second} {
		b := batch(id)
		if id == second {
			b.Sessions[0].ID = s.ScopedID("session", "second")
			b.Turns[0].ID = s.ScopedID("turn", "second")
			b.Turns[0].SessionID = b.Sessions[0].ID
			b.Observations[0].ID = s.ScopedID("observation", "second")
			b.Observations[0].SessionID = b.Sessions[0].ID
			b.Observations[0].TurnID = b.Turns[0].ID
			b.Usage[0].ID = s.ScopedID("usage", "second")
			b.Usage[0].SessionID = b.Sessions[0].ID
			b.Usage[0].TurnID = b.Turns[0].ID
		}
		if err := s.Apply(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/acme/foo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) != 1 {
		t.Fatalf("queue: %+v %v", queue, err)
	}
	cursorA, _, _ := s.Cursor(ctx, first)
	cursorB, _, _ := s.Cursor(ctx, second)
	scope := queue[0].ScopeID
	if err := s.AckReconciledTimeInvalidations(ctx, scope, 1, first, cursorA); !errors.Is(err, ErrConflict) {
		t.Fatalf("first source must not consume queue: %v", err)
	}
	if pending, _ := s.ListTimeInvalidations(ctx, 10); len(pending) != 1 {
		t.Fatal("first source lost scope queue")
	}
	// A text-only index change has the same source cursor but invalidates
	// that source's decisions; its previous completion must not count.
	indexID := s.ScopedID("indexed", "first")
	if err := s.ReplaceIndexedActivities(ctx, first, cursorA, []IndexedActivity{{ID: indexID, Text: "synthetic alpha"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckReconciledTimeInvalidations(ctx, scope, 1, second, cursorB); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale index completion consumed queue: %v", err)
	}
	if pending, _ := s.ListTimeInvalidations(ctx, 10); len(pending) != 1 {
		t.Fatal("index change lost pending work")
	}
	if err := s.AckReconciledTimeInvalidations(ctx, scope, 1, first, cursorA); err != nil {
		t.Fatalf("index replay completion: %v", err)
	}

	if pending, _ := s.ListTimeInvalidations(ctx, 10); len(pending) != 0 {
		t.Fatal("completed scope retained queue")
	}
	// A new import revision cannot reuse old source completion markers.
	changed := record
	changed.EndUTC = changed.EndUTC.Add(time.Second)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, changed)); err != nil {
		t.Fatal(err)
	}
	revision, _, err := s.TimeScopeRevision(ctx, scope)
	if err != nil || revision <= 1 {
		t.Fatalf("revision: %d %v", revision, err)
	}
	if err := s.AckReconciledTimeInvalidations(ctx, scope, revision, second, cursorB); !errors.Is(err, ErrConflict) {
		t.Fatal("new revision reused old source completion")
	}
	if err := s.AckReconciledTimeInvalidations(ctx, scope, revision, first, cursorA); err != nil {
		t.Fatalf("new revision completed: %v", err)
	}
}

func TestReconciliationAckDeleteFailureRollsBackCompletion(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	r := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/acme/foo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, r)); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(q) != 1 {
		t.Fatal("missing queue")
	}
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_completion BEFORE DELETE ON time_invalidations BEGIN SELECT RAISE(FAIL,'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.AckReconciledTimeInvalidations(ctx, q[0].ScopeID, 1, source, cursor); err == nil {
		t.Fatal("queue failure accepted")
	}
	if pending, _ := s.ListTimeInvalidations(ctx, 10); len(pending) != 1 {
		t.Fatal("failed delete lost queue")
	}
	var markers int
	key := s.ScopedID("reconciliation-source-completion", q[0].ScopeID, source)
	if err := s.db.QueryRow(`SELECT count(*) FROM reconciliation_cursors WHERE scope_id=?`, key).Scan(&markers); err != nil || markers != 0 {
		t.Fatalf("failed delete published completion: %d %v", markers, err)
	}
}
