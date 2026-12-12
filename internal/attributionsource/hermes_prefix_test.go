//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package attributionsource

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestHermesPreparedPrefixAllowsNewTurnButRejectsEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.db")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`PRAGMA journal_mode=WAL;
 CREATE TABLE sessions(id TEXT PRIMARY KEY,parent_session_id TEXT,created_source TEXT,started_at REAL,cwd TEXT,git_repo_root TEXT,git_branch TEXT);
 CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,timestamp REAL,role TEXT,display_kind TEXT,_compressed_summary INTEGER,message_uid TEXT,content TEXT);
 CREATE INDEX idx_messages_session ON messages(session_id,timestamp);
 INSERT INTO sessions(id,created_source,started_at) VALUES('s','tui',100);
 INSERT INTO messages(id,session_id,timestamp,role,message_uid,content) VALUES (1,'s',111,'user','uid1','recent')`)
	if e != nil {
		t.Fatal(e)
	}
	const start = "1970-01-01T00:01:40.000Z"
	const end = "1970-01-01T00:04:00.000Z"
	ctx := context.Background()
	inv := map[string]Entry{"H": {Agent: "hermes", SourcePath: path, NativeSessionID: "s"}}
	initial, e := ReadHermesInputs(ctx, path, start, end, inv)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("INSERT INTO messages(id,session_id,timestamp,role,message_uid,content) VALUES(2,'s',150,'user','uid2','later')"); e != nil {
		t.Fatal(e)
	}
	if e = initial.VerifyPrefix(ctx, path, start, end, inv); e != nil {
		t.Fatal(e)
	}
	next, e := ReadHermesInputs(ctx, path, start, end, inv)
	if e != nil || next.Digest == initial.Digest || len(next.Sessions["s"]) != 2 {
		t.Fatal("new turn lost")
	}
	if _, e = db.Exec("UPDATE messages SET content='edited' WHERE id=1"); e != nil {
		t.Fatal(e)
	}
	if initial.VerifyPrefix(ctx, path, start, end, inv) == nil {
		t.Fatal("edit accepted")
	}
}
