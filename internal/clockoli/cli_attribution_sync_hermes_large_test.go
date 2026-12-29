package clockoli

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestHermesInputStateAllowsLargeMainForBoundedPreflight(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(automaticHermesMaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	state, err := hermesInputState(path)
	if err != nil || state[0].size() != automaticHermesMaxBytes+1 {
		t.Fatalf("large input preflight: size=%d err=%v", state[0].size(), err)
	}
}

func TestHermesInputPhysicalStampDetectsRestoredMtimeRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := hermesInputPhysicalStamp(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := hermesInputPhysicalStamp(path)
	if err != nil || before == after {
		t.Fatalf("restored-mtime rewrite undetected: err=%v", err)
	}
}

// A large SQLite file with free pages can still yield a bounded seal. A large
// live payload must be rejected before VACUUM allocates another giant database.
func TestAutomaticHermesLargeFileRequiresBoundedCompactedOutput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	db, live := syntheticLiveHermes(t, home, ".")
	if _, err := db.Exec(`CREATE TABLE filler(payload BLOB)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO filler VALUES(zeroblob(?))`, automaticHermesMaxBytes+4096); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	sources, err := ai.LocalHermesSQLiteSources(context.Background())
	if err != nil || len(sources) != 1 {
		t.Fatalf("discovery: %d %v", len(sources), err)
	}
	if info, err := os.Stat(live); err != nil || info.Size() <= automaticHermesMaxBytes {
		t.Fatalf("expected large live file: %v %v", info, err)
	}
	if _, err := automaticSealedHermesState(context.Background(), root, sources); err == nil {
		t.Fatal("large live payload was copied")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("failed seal left artifacts: %d %v", len(entries), err)
	}
	writer, err := sql.Open("sqlite", live)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(`DELETE FROM filler`); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	diagnostic, err := sql.Open("sqlite", "file:"+live+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var pages, freePages, pageSize int64
	if err := diagnostic.QueryRow(`pragma page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if err := diagnostic.QueryRow(`pragma freelist_count`).Scan(&freePages); err != nil {
		t.Fatal(err)
	}
	if err := diagnostic.QueryRow(`pragma page_size`).Scan(&pageSize); err != nil {
		t.Fatal(err)
	}
	if err := diagnostic.Close(); err != nil {
		t.Fatal(err)
	}
	if pages*pageSize <= automaticHermesMaxBytes || (pages-freePages)*pageSize >= automaticHermesMaxBytes {
		t.Fatalf("expected large mostly-free SQLite file: pages=%d free=%d page size=%d", pages, freePages, pageSize)
	}
	sources, err = ai.LocalHermesSQLiteSources(context.Background())
	if err != nil || len(sources) != 1 {
		t.Fatalf("rediscovery: %d %v", len(sources), err)
	}
	seal, err := automaticSealedHermesState(context.Background(), root, sources)
	if err != nil {
		t.Fatalf("large mostly-free file cannot make compact seal: %v", err)
	}
	info, err := os.Stat(seal)
	if err != nil || info.Size() >= automaticHermesMaxBytes {
		t.Fatalf("unbounded compacted seal: %v %v", info, err)
	}
}
