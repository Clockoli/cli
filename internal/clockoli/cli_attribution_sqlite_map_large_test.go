package clockoli

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

// SQLite file bytes are not the amount of native metadata projected by a
// bounded reader. Unrelated pages must not make a source permanently ineligible.
func TestSelectedSQLiteMappingDoesNotChargeWholeDatabaseBytes(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "absent-claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "opencode"))
	hermesDB, hermesLive := syntheticLiveHermes(t, root, "hermes")
	if _, err := hermesDB.Exec(`CREATE TABLE padding(unrelated BLOB); INSERT INTO padding VALUES(zeroblob(9*1024*1024)); PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	defer hermesDB.Close()
	sealRoot := filepath.Join(root, "seals")
	if err := os.Mkdir(sealRoot, 0700); err != nil {
		t.Fatal(err)
	}
	identity, err := os.Open(hermesLive)
	if err != nil {
		t.Fatal(err)
	}
	stat, err := identity.Stat()
	if err != nil {
		t.Fatal(err)
	}
	physical, err := ai.HermesMainFileIdentity(identity, stat)
	identity.Close()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := automaticSealedHermesState(context.Background(), sealRoot, []ai.LocalActivitySource{{Harness: "hermes", Type: "sqlite", Path: hermesLive, FileIdentity: physical}})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(sealed); err != nil || info.Size() <= 8<<20 {
		t.Fatalf("Hermes fixture not large: %v", err)
	}

	openPath := filepath.Join(root, "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(openPath), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", openPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE session(id TEXT); CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT); CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER); CREATE TABLE padding(unrelated BLOB);`,
		`INSERT INTO session VALUES('s'); INSERT INTO message VALUES('u','s',1796100000000,'{"role":"user"}'); INSERT INTO part VALUES('p','u','s','{"type":"text","text":"Fix a synthetic task"}',1796100000000); INSERT INTO padding VALUES(zeroblob(9*1024*1024));`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(openPath); err != nil || info.Size() <= 8<<20 {
		t.Fatalf("OpenCode fixture not large: %v", err)
	}

	for _, tc := range []struct {
		name, state string
		selected    map[string]bool
		want        string
	}{
		{"hermes", sealed, map[string]bool{"hermes": true}, "synthetic"},
		{"opencode", "", map[string]bool{"opencode": true}, "s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed := map[string]bool{}
			if tc.name == "opencode" {
				allowed["opencode\x00"+openPath] = true
			}
			mapped, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), tc.state, 1024, tc.selected, 32, allowed, 0, nil, filepath.Join(root, "progress-"+tc.name))
			if err != nil || deferred != 0 || len(mapped) != 1 {
				t.Fatalf("mapped=%d deferred=%d err=%v", len(mapped), deferred, err)
			}
			for _, entry := range mapped {
				if entry.NativeSessionID != tc.want {
					t.Fatalf("native session mismatch: %q", entry.NativeSessionID)
				}
			}
		})
	}
}
