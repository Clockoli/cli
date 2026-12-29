//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestScopedReconciliationAckRejectsUnprocessedSourcesAndRevision(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/acme/foo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) != 1 {
		t.Fatal("expected one pending invalidation")
	}
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AckReconciledTimeInvalidations(ctx, queue[0].ScopeID, 2, source, cursor); !errors.Is(err, ErrConflict) {
		t.Fatal("stale scope revision acknowledged")
	}
	other := s.ScopedID("source", "unprocessed")
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sources(source_id,harness,type,generation,offset,fingerprint,status,source_size,source_identity) VALUES(?,?,?,?,?,?,?,?,?)`, other, "codex", "jsonl", 1, 42, s.ScopedID("fingerprint", "other"), "complete", 42, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.AckReconciledTimeInvalidations(ctx, queue[0].ScopeID, 1, source, cursor); !errors.Is(err, ErrConflict) {
		t.Fatal("queue discarded while another source remained unprocessed")
	}
	queue, err = s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) != 1 {
		t.Fatal("failed ack modified pending work")
	}
}
