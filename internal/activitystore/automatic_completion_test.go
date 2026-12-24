//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"strings"
	"testing"
)

func TestAutomaticCompletionIsolatedDurableAndIdempotent(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	marker := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	if ok, err := s.AutomaticCompletion(ctx, marker); err != nil || ok {
		t.Fatalf("before: %v %v", ok, err)
	}
	if err := s.CommitAutomaticCompletion(ctx, marker); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitAutomaticCompletion(ctx, marker); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AutomaticCompletion(ctx, other); err != nil || ok {
		t.Fatalf("other: %v %v", ok, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenExisting(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if ok, err := reopened.AutomaticCompletion(ctx, marker); err != nil || !ok {
		t.Fatalf("restart: %v %v", ok, err)
	}
	// A normal reconciliation cursor key is in a different HMAC domain.
	key := reopened.ScopedID("automatic-matching-completion-v1", marker)
	if _, ok, err := reopened.ReadReconciliationCursor(ctx, reopened.ScopedID("reconciliation-source-completion", marker)); err != nil || ok {
		t.Fatalf("domain collision: %v %v", ok, err)
	}
	if cursor, ok, err := reopened.ReadReconciliationCursor(ctx, key); err != nil || !ok || cursor.EvidenceID != key || cursor.ScopeRevision != 0 {
		t.Fatalf("marker row: %+v %v %v", cursor, ok, err)
	}
	if err := reopened.CommitAutomaticCompletion(ctx, "raw-path"); err == nil {
		t.Fatal("non-digest marker accepted")
	}
}
