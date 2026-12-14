package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestSelectedJSONLCursorDigestRequiresCompleteEOF(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "store.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(root, "synthetic.jsonl")
	if err := os.WriteFile(path, []byte("line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := store.SourceID("codex", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	// The intentionally synthetic fingerprint differs from the file hash: this
	// tests cursor selection, not physical proof (the mapper provides that).
	want := strings.Repeat("a", 64)
	cursor := activitystore.CursorState{Generation: 1, Offset: 5, SourceSize: 5, Fingerprint: want, Status: "complete"}
	if err := store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "codex", Type: "jsonl", CursorState: cursor}, Outcome: activitystore.ScanOutcome{Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	if got, err := selectedJSONLCursorDigest(ctx, store, id, path); err != nil || got != want {
		t.Fatalf("cursor digest = %q, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("longer\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := selectedJSONLCursorDigest(ctx, store, id, path); err == nil {
		t.Fatal("changed source size accepted")
	}
	if err := os.WriteFile(path, []byte("line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	incomplete := cursor
	incomplete.Offset--
	incomplete.Status = "partial"
	partialID, err := store.SourceID("claude", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: partialID, Harness: "claude", Type: "jsonl", CursorState: incomplete}, Outcome: activitystore.ScanOutcome{Status: "partial"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := selectedJSONLCursorDigest(ctx, store, partialID, path); err == nil {
		t.Fatal("partial cursor accepted")
	}
}

func TestIncrementalPrefixDefersLargeAppendWithoutTotalSourceLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(incrementalPrefixMaxBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if incrementalPrefix(path, incrementalPrefixMaxBytes+1, strings.Repeat("0", 64)) {
		t.Fatal("large prefix reused")
	}
}

func TestIncrementalPrefixSharesInvocationBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "small.jsonl")
	if err := os.WriteFile(path, []byte("line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	hash, err := runPreparationHash(path)
	if err != nil {
		t.Fatal(err)
	}
	remaining := int64(5)
	if !incrementalPrefixBudget(path, 5, hash, &remaining) || remaining != 0 {
		t.Fatal("first bounded prefix rejected")
	}
	if incrementalPrefixBudget(path, 5, hash, &remaining) {
		t.Fatal("second prefix exceeded invocation budget")
	}
}

func TestDailyReplayVerifiesLargeSharedPrefixOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "append.jsonl")
	data := make([]byte, 9<<20)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	digest, err := runPreparationHash(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, append(data, 'x'), 0600); err != nil {
		t.Fatal(err)
	}
	budget := int64(len(data))
	proofs := map[prefixProof]bool{}
	key := prefixProof{path, int64(len(data)), digest}
	for i := 0; i < 5; i++ {
		if !key.verify(proofs, &budget) || budget != 0 {
			t.Fatal("prefix not shared", i)
		}
	}
	key.hash = strings.Repeat("a", 64)
	budget = int64(len(data))
	if key.verify(proofs, &budget) {
		t.Fatal("wrong prefix accepted")
	}
}
