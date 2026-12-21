package clockoli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func syntheticLiveHermes(t *testing.T, root, name string) (*sql.DB, string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA wal_autocheckpoint=0`,
		`CREATE TABLE sessions(id TEXT PRIMARY KEY, started_at REAL, ended_at REAL, title TEXT, cwd TEXT, git_repo_root TEXT, git_branch TEXT, parent_session_id TEXT, created_source TEXT)`,
		`CREATE TABLE messages(id INTEGER PRIMARY KEY, session_id TEXT, timestamp REAL, content TEXT, message_uid TEXT, role TEXT, display_kind TEXT, _compressed_summary INTEGER)`,
		`INSERT INTO sessions(id,started_at,created_source) VALUES('synthetic',1780000000,'local')`,
		`INSERT INTO messages(id,session_id,timestamp,content,message_uid,role) VALUES(1,'synthetic',1780000001,'synthetic work','uid1','user')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path + "-wal"); err != nil {
		t.Fatal("fixture requires live WAL")
	}
	return db, path
}

func TestAutomaticHermesSealsCommittedWALAndStableDigest(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "absent-claude"))
	db, live := syntheticLiveHermes(t, home, ".")
	defer db.Close()
	root := filepath.Join(home, "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	sources, err := ai.LocalHermesSQLiteSources(context.Background())
	if err != nil || len(sources) != 1 {
		t.Fatalf("discovery count=%d err=%v", len(sources), err)
	}
	first, err := automaticSealedHermesState(context.Background(), root, sources)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	assertSealed := func(path string, rows int) {
		t.Helper()
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 {
			t.Fatal("unsafe seal")
		}
		if err := ai.CheckHermesSourceSealed(path); err != nil {
			t.Fatal("seal sidecar")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if !strings.Contains(filepath.Base(path), hex.EncodeToString(sum[:])) {
			t.Fatal("digest mismatch")
		}
		read, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
		if err != nil {
			t.Fatal(err)
		}
		defer read.Close()
		var count int
		if err := read.QueryRow("select count(*) from messages").Scan(&count); err != nil || count != rows {
			t.Fatalf("rows=%d err=%v", count, err)
		}
	}
	assertSealed(first, 1)
	inventory, err := automaticAttributionSourceMap(context.Background(), first)
	if err != nil || len(inventory) != 1 {
		t.Fatalf("native map count=%d err=%v", len(inventory), err)
	}
	again, err := automaticSealedHermesState(context.Background(), root, sources)
	if err != nil || again != first {
		t.Fatalf("unstable seal: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO messages(id,session_id,timestamp,content,message_uid,role) VALUES(2,'synthetic',1780000002,'changed work','uid2','user')`); err != nil {
		t.Fatal(err)
	}
	changed, err := automaticSealedHermesState(context.Background(), root, sources)
	if err != nil || changed == first {
		t.Fatalf("changed seal not distinct: %v", err)
	}
	assertSealed(first, 1)
	assertSealed(changed, 2)
	if info, err := os.Stat(live + "-wal"); err != nil || info.Size() == 0 {
		t.Fatal("live WAL was checkpointed")
	}
}

func TestAutomaticHermesRejectsMultipleCorruptAndSymlink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	root := filepath.Join(home, "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	db, _ := syntheticLiveHermes(t, home, ".")
	defer db.Close()
	other, _ := syntheticLiveHermes(t, filepath.Join(home, "profiles"), "second")
	defer other.Close()
	sources, err := ai.LocalHermesSQLiteSources(context.Background())
	if err != nil || len(sources) != 2 {
		t.Fatal("multiple-source fixture")
	}
	if _, err := automaticSealedHermesState(context.Background(), root, sources); err == nil {
		t.Fatal("multiple sources accepted")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("failed seal left artifact")
	}
	corrupt := filepath.Join(home, "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("not sqlite"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := automaticSealedHermesState(context.Background(), root, []ai.LocalActivitySource{{Harness: "hermes", Type: "sqlite", Path: corrupt}}); err == nil {
		t.Fatal("corrupt accepted")
	}
	link := filepath.Join(home, "link.db")
	if err := os.Symlink(corrupt, link); err != nil {
		t.Fatal(err)
	}
	if _, err := automaticSealedHermesState(context.Background(), root, []ai.LocalActivitySource{{Harness: "hermes", Type: "sqlite", Path: link}}); err == nil {
		t.Fatal("symlink accepted")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("rejected source left artifact")
	}
	walLink := corrupt + "-wal"
	if err := os.Symlink(corrupt, walLink); err != nil {
		t.Fatal(err)
	}
	if _, err := automaticSealedHermesState(context.Background(), root, []ai.LocalActivitySource{{Harness: "hermes", Type: "sqlite", Path: corrupt}}); err == nil {
		t.Fatal("symlinked WAL accepted")
	}
	if err := os.Remove(walLink); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(home, "large.db")
	f, err := os.OpenFile(large, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(automaticHermesMaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := automaticSealedHermesState(context.Background(), root, []ai.LocalActivitySource{{Harness: "hermes", Type: "sqlite", Path: large}}); err == nil {
		t.Fatal("oversized input accepted")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("rejected source left artifact")
	}
}
