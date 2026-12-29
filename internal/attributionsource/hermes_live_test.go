package attributionsource

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestBuildHermesLiveDateBoundedWALAndIdentity(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.db")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`PRAGMA journal_mode=WAL`,
		`CREATE TABLE sessions(id TEXT PRIMARY KEY,started_at REAL,ended_at REAL,title TEXT,cwd TEXT,git_repo_root TEXT,git_branch TEXT,parent_session_id TEXT)`,
		`CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,timestamp REAL,content TEXT,message_uid TEXT,role TEXT,display_kind TEXT,_compressed_summary INTEGER)`,
		`CREATE INDEX messages_session_date ON messages(session_id,timestamp)`,
		`INSERT INTO sessions VALUES('parent',1795000000,NULL,'Parent',NULL,NULL,NULL,NULL),('old',1795000100,NULL,'OLD_COHORT_TITLE_CANARY',NULL,NULL,NULL,'parent'),('unmapped',1796000000,NULL,'Unmapped',NULL,NULL,NULL,NULL)`,
		`INSERT INTO messages VALUES(1,'old',1796000000,'prior','x','user',NULL,0),(2,'old',1796100000,'selected request','x','user',NULL,0),(3,'old',1796100001,'excluded assistant','a','assistant',NULL,0),(4,'unmapped',1796100002,'unmapped request','u','user',NULL,0),(5,'old',1796200000,'future request','z','user',NULL,0)`,
	} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	key := filepath.Join(dir, "key")
	if err = os.WriteFile(key, []byte("test-key"), 0600); err != nil {
		t.Fatal(err)
	}
	inventory := filepath.Join(dir, "map")
	raw, _ := json.Marshal(map[string]Entry{"native-alias": {Agent: "hermes", NativeSessionID: "old"}})
	if err = os.WriteFile(inventory, raw, 0600); err != nil {
		t.Fatal(err)
	}
	config := Config{SourceMap: inventory, IdentityKey: key, HermesState: state, Output: filepath.Join(dir, "full.db"), TitlesOutput: filepath.Join(dir, "titles.db"), HermesLive: true, CohortStartUTC: "2026-12-01T00:00:00Z", CutoffUTC: "2026-12-02T00:00:00Z"}
	// A committed but uncheckpointed WAL row must be visible, including for an old session.
	result, err := Build(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	if result.Counts["sources_hermes"] != 1 || result.Counts["requests_hermes"] != 1 || result.Counts["inherited_hermes"] != 0 || result.Counts["hermes_session_not_in_frozen_inventory"] != 0 {
		t.Fatalf("counts: %#v", result.Counts)
	}
	output, err := sql.Open("sqlite", config.Output)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	var sid, origin, request string
	if err = output.QueryRow(`SELECT s.source_id,g.origin,g.request FROM sources s JOIN segments g ON s.source_id=g.source_id`).Scan(&sid, &origin, &request); err != nil {
		t.Fatal(err)
	}
	if sid != "native-alias" || origin != "hermes.direct_user" || request != "selected request" {
		t.Fatalf("identity/selection: %q %q %q", sid, origin, request)
	}
	var lineage string
	if err = output.QueryRow(`SELECT lineage_id FROM sources`).Scan(&lineage); err != nil {
		t.Fatal(err)
	}
	if lineage != sourceID([]byte("test-key"), "hermes", "parent") {
		t.Fatal("lost native parent lineage")
	}
	var title sql.NullString
	if err := output.QueryRow(`SELECT title FROM sources WHERE source_id='native-alias'`).Scan(&title); err != nil || title.Valid {
		t.Fatal("pre-window Hermes session title entered bounded source index")
	}
	var fulltextCount int
	if err := output.QueryRow(`SELECT count(*) FROM fulltext WHERE fulltext MATCH 'OLD_COHORT_TITLE_CANARY'`).Scan(&fulltextCount); err != nil || fulltextCount != 0 {
		t.Fatal("pre-window Hermes title entered FTS")
	}
	if _, err = os.Stat(state + "-wal"); err != nil {
		t.Fatalf("WAL missing while writer open: %v", err)
	}
}

func TestBuildHermesLiveRejectsUnboundedAndDoesNotCreateOutput(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	os.WriteFile(key, []byte("k"), 0600)
	inventory := filepath.Join(dir, "map")
	os.WriteFile(inventory, []byte(`{"alias":{"agent":"hermes","native_session_id":"s"}}`), 0600)
	c := Config{SourceMap: inventory, IdentityKey: key, HermesState: filepath.Join(dir, "missing.db"), Output: filepath.Join(dir, "full.db"), TitlesOutput: filepath.Join(dir, "title.db"), HermesLive: true, CutoffUTC: "2026-12-02T00:00:00Z"}
	_, err := Build(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "CohortStartUTC") {
		t.Fatalf("missing start: %v", err)
	}
	if _, err = os.Stat(c.Output); !os.IsNotExist(err) {
		t.Fatalf("output created: %v", err)
	}
	c.CohortStartUTC = "2026-12-02T00:00:00Z"
	if _, err = Build(context.Background(), c); err == nil {
		t.Fatal("empty window accepted")
	}
	if _, err = BuildSealed(context.Background(), c); err == nil {
		t.Fatal("sealed reader accepted live WAL")
	}
}

func TestBuildHermesLiveRequiresIndex(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.db")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,started_at REAL,ended_at REAL,title TEXT,cwd TEXT,git_repo_root TEXT,git_branch TEXT,parent_session_id TEXT);
	CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,timestamp REAL,content TEXT,message_uid TEXT,role TEXT,display_kind TEXT,_compressed_summary INTEGER);
	INSERT INTO sessions VALUES('old',1795000000,NULL,NULL,NULL,NULL,NULL,NULL);
	INSERT INTO messages VALUES(1,'old',1796100000,'request','u','user',NULL,0)`)
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	os.WriteFile(key, []byte("k"), 0600)
	inventory := filepath.Join(dir, "map")
	os.WriteFile(inventory, []byte(`{"alias":{"agent":"hermes","native_session_id":"old"}}`), 0600)
	c := Config{SourceMap: inventory, IdentityKey: key, HermesState: state, Output: filepath.Join(dir, "out.db"), TitlesOutput: filepath.Join(dir, "titles.db"), HermesLive: true, CohortStartUTC: "2026-12-01T00:00:00Z", CutoffUTC: "2026-12-02T00:00:00Z"}
	if _, err = Build(context.Background(), c); err == nil || !strings.Contains(err.Error(), "index") {
		t.Fatalf("unindexed scan accepted: %v", err)
	}
	if _, err = os.Stat(c.Output); !os.IsNotExist(err) {
		t.Fatalf("partial output retained: %v", err)
	}
}
