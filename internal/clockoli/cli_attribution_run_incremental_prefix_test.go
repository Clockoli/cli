package clockoli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestIncrementalSQLiteRequiresCompleteSealedCurrentSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.sqlite")
	if err := os.WriteFile(path, []byte("old sqlite bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	old, err := runPreparationHash(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := incrementalEntry{SourceSHA: old, SourceSize: 16, SourceIdentity: "physical-id"}
	if err := os.WriteFile(path, []byte("rewritten sqlite pages"), 0600); err != nil {
		t.Fatal(err)
	}
	size := int64(len("rewritten sqlite pages"))
	cursor := activitystore.CursorState{Status: "complete", Offset: size, SourceSize: size, SourceIdentity: "physical-id"}
	if incrementalPrefix(path, entry.SourceSize, entry.SourceSHA) {
		t.Fatal("fixture did not rewrite SQLite prefix")
	}
	if !incrementalSourceContentStable(path, entry, cursor, size, true) {
		t.Fatal("complete sealed SQLite rejected solely for prefix rewrite")
	}
	if incrementalSourceContentStable(path, entry, cursor, size, false) {
		t.Fatal("JSONL prefix rewrite reused")
	}
	replaced := cursor
	replaced.SourceIdentity = "replacement-id"
	if incrementalSourceContentStable(path, entry, replaced, size, true) {
		t.Fatal("replaced SQLite source reused")
	}
	partial := cursor
	partial.Status = "partial"
	if incrementalSourceContentStable(path, entry, partial, size, true) {
		t.Fatal("partial SQLite cursor reused")
	}
	partial = cursor
	partial.Offset--
	if incrementalSourceContentStable(path, entry, partial, size, true) {
		t.Fatal("incomplete SQLite cursor reused")
	}
	if err := os.WriteFile(path+"-wal", []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}
	if incrementalSourceContentStable(path, entry, cursor, size, true) {
		t.Fatal("SQLite with unsealed WAL reused")
	}
}

func TestIncrementalSourcePrefixAppendReplacementAndDeletion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	first := "first complete line\n"
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	hash, err := runPreparationHash(path)
	if err != nil {
		t.Fatal(err)
	}
	if !incrementalPrefix(path, int64(len(first)), hash) {
		t.Fatal("original source rejected")
	}
	if err := os.WriteFile(path, []byte(first+"appended line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !incrementalPrefix(path, int64(len(first)), hash) {
		t.Fatal("append invalidated original prefix")
	}
	if err := os.WriteFile(path, []byte("changed complete line\nappended line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if incrementalPrefix(path, int64(len(first)), hash) {
		t.Fatal("replacement reused")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if incrementalPrefix(path, int64(len(first)), hash) {
		t.Fatal("deleted source reused")
	}
}
