package attributionopencode

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestSnapshotNativeJoinAndWALRevision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE session(id TEXT); CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT); CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);`,
		`INSERT INTO session VALUES('s'); INSERT INTO message VALUES('u','s',1796100000000,'{"role":"user"}'); INSERT INTO message VALUES('a','s',1796100000001,'{"role":"assistant"}');`,
		`PRAGMA journal_mode=WAL`,
		`INSERT INTO part VALUES('p','u','s','{"type":"text","text":"Fix a synthetic task"}',1796100000000); INSERT INTO part VALUES('secret','a','s','{"type":"text","text":"assistant private"}',1796100000001);`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	first, err := Read(context.Background(), path)
	if err != nil || len(first.Users) != 1 || first.Users[0].SessionID != "s" || first.Users[0].MessageID != "u" || first.Users[0].Ordinal != 1 || first.Users[0].Text != "Fix a synthetic task" || first.Fingerprint == "" {
		t.Fatalf("snapshot failed: %+v %v", first, err)
	}
	if _, err := db.Exec(`UPDATE part SET data='{"type":"text","text":"Change a synthetic task"}' WHERE id='p'`); err != nil {
		t.Fatal(err)
	}
	next, err := Read(context.Background(), path)
	if err != nil || first.Cursor != next.Cursor || first.Fingerprint == next.Fingerprint {
		t.Fatalf("WAL cursor falsely proves text stability: %v", err)
	}
	if err := Verify(first.Fingerprint, next); err == nil {
		t.Fatal("accepted changed WAL contents")
	}
	if _, err := db.Exec(`DELETE FROM part WHERE id='p'`); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(context.Background(), path); err == nil {
		t.Fatal("accepted missing direct-user text")
	}
}
