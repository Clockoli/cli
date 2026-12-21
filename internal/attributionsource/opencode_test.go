package attributionsource

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/attributionopencode"
	_ "modernc.org/sqlite"
)

func TestBuildOpenCodeNativeUserOnlyAndMissingText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "native.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE session(id TEXT); CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT); CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);`,
		`INSERT INTO session VALUES('s'); INSERT INTO message VALUES('u','s',1796100000000,'{"role":"user"}'); INSERT INTO message VALUES('a','s',1796100000001,'{"role":"assistant"}'); INSERT INTO part VALUES('p','u','s','{"type":"text","text":"Fix synthetic issue 42"}',1796100000000); INSERT INTO part VALUES('q','a','s','{"type":"text","text":"assistant secret"}',1796100000001);`,
	} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := attributionopencode.Read(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err = os.WriteFile(key, []byte("synthetic-key"), 0600); err != nil {
		t.Fatal(err)
	}
	mapPath := filepath.Join(dir, "map.json")
	entries := map[string]Entry{"O1": {Agent: "opencode", SourcePath: path, NativeSessionID: "s"}}
	body, _ := json.Marshal(entries)
	if err = os.WriteFile(mapPath, body, 0600); err != nil {
		t.Fatal(err)
	}
	hermes := filepath.Join(dir, "hermes.sqlite")
	hdb, err := sql.Open("sqlite", hermes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hdb.Exec(`CREATE TABLE sessions(id TEXT,started_at REAL,ended_at REAL,title TEXT,cwd TEXT,git_repo_root TEXT,git_branch TEXT,parent_session_id TEXT); CREATE TABLE messages(id INTEGER,session_id TEXT,timestamp REAL,content TEXT,message_uid TEXT,role TEXT,display_kind TEXT,_compressed_summary INTEGER)`); err != nil {
		t.Fatal(err)
	}
	hdb.Close()
	build := func(name string) (Result, error) {
		return Build(context.Background(), Config{SourceMap: mapPath, IdentityKey: key, HermesState: hermes, Output: filepath.Join(dir, name+".sqlite"), TitlesOutput: filepath.Join(dir, name+"-titles.sqlite"), CutoffUTC: "2026-12-04T00:00:00.000Z"})
	}
	got, err := build("first")
	if err != nil {
		t.Fatal(err)
	}
	if got.Counts["sources_opencode"] != 1 || got.Counts["requests_opencode"] != 1 {
		t.Fatalf("counts %+v", got.Counts)
	}
	indexed, err := sql.Open("sqlite", filepath.Join(dir, "first.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer indexed.Close()
	var request, fingerprint string
	if err = indexed.QueryRow(`SELECT request FROM segments WHERE source_id='O1'`).Scan(&request); err != nil || request != "Fix synthetic issue 42" {
		t.Fatalf("request %q %v", request, err)
	}
	if err = indexed.QueryRow(`SELECT source_fingerprint FROM sources WHERE source_id='O1'`).Scan(&fingerprint); err != nil || fingerprint != snap.Fingerprint {
		t.Fatalf("fingerprint mismatch %v", err)
	}
	if _, err = db.Exec(`DELETE FROM part WHERE id='p'`); err != nil {
		t.Fatal(err)
	}
	if _, err = build("missing"); err == nil {
		t.Fatal("missing text silently omitted")
	}
	if _, err = os.Stat(filepath.Join(dir, "missing.sqlite")); !os.IsNotExist(err) {
		t.Fatal("partial index retained")
	}
}
