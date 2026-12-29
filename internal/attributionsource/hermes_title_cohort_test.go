package attributionsource

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestBuildSealedCohortOmitsPreWindowHermesTitle(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.sqlite")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE TABLE sessions(id TEXT,started_at REAL,ended_at REAL,title TEXT,cwd TEXT,git_repo_root TEXT,git_branch TEXT,parent_session_id TEXT); CREATE TABLE messages(id INTEGER,session_id TEXT,timestamp REAL,content TEXT,message_uid TEXT,role TEXT,display_kind TEXT,_compressed_summary INTEGER)`,
		`INSERT INTO sessions VALUES('old',1795000000,NULL,'OLD_COHORT_TITLE_CANARY',NULL,NULL,NULL,NULL),('new',1796100000,NULL,'Current synthetic title',NULL,NULL,NULL,NULL)`,
		`INSERT INTO messages VALUES(1,'old',1796100100,'Current synthetic user instruction','a','user',NULL,0),(2,'new',1796100200,'Other synthetic user instruction','b','user',NULL,0)`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	put := func(name, value string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	inventory, err := json.Marshal(map[string]Entry{"H-old": {Agent: "hermes", NativeSessionID: "old"}, "H-new": {Agent: "hermes", NativeSessionID: "new"}})
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "index.sqlite")
	if _, err := BuildSealed(context.Background(), Config{
		SourceMap: put("inventory.json", string(inventory)), IdentityKey: put("key", "synthetic-key"),
		HermesState: state, Output: output, TitlesOutput: filepath.Join(dir, "titles.sqlite"),
		CohortStartUTC: "2026-12-01T00:00:00Z", CutoffUTC: "2026-12-02T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	index, err := sql.Open("sqlite", output)
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()
	var old, current sql.NullString
	if err := index.QueryRow(`SELECT title FROM sources WHERE source_id='H-old'`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if err := index.QueryRow(`SELECT title FROM sources WHERE source_id='H-new'`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if old.Valid || !current.Valid || current.String != "Current synthetic title" {
		t.Fatal("Hermes title was not bounded by session start")
	}
	var n int
	if err := index.QueryRow(`SELECT count(*) FROM fulltext WHERE fulltext MATCH 'OLD_COHORT_TITLE_CANARY'`).Scan(&n); err != nil || n != 0 {
		t.Fatal("pre-window Hermes title entered source search")
	}
	if err := index.QueryRow(`SELECT count(*) FROM segments WHERE origin='hermes.direct_user'`).Scan(&n); err != nil || n != 2 {
		t.Fatal("in-window Hermes instructions lost")
	}
}
