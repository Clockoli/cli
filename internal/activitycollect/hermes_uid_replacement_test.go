package activitycollect

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestHermesCopiedUIDSourceReplacement(t *testing.T) {
	s, db, src, _ := hermesFixture(t)
	for _, q := range []string{`INSERT INTO sessions(id) VALUES('old-first')`, `INSERT INTO sessions(id) VALUES('old-second')`, `INSERT INTO messages(id,session_id,role,timestamp,message_uid) VALUES(1,'old-first','assistant',1795626000,'copy-private')`, `INSERT INTO messages(id,session_id,role,timestamp,message_uid) VALUES(2,'old-second','assistant',1795626000,'copy-private')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := CollectHermes(context.Background(), s, src); err != nil || out.Observations != 1 {
		t.Fatalf("initial: %+v %v", out, err)
	}
	prior := hermesCursor(t, s, src)
	replacement := filepath.Join(filepath.Dir(src.Path), "replacement.db")
	next, err := sql.Open("sqlite", replacement)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,timestamp REAL,message_uid TEXT)`, `CREATE TABLE sessions(id TEXT PRIMARY KEY)`, `INSERT INTO sessions(id) VALUES('new-first')`, `INSERT INTO sessions(id) VALUES('new-second')`, `INSERT INTO messages(id,session_id,role,timestamp,message_uid) VALUES(1,'new-first','assistant',1795626000,'copy-private')`, `INSERT INTO messages(id,session_id,role,timestamp,message_uid) VALUES(2,'new-second','assistant',1795626000,'copy-private')`} {
		if _, err := next.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, src.Path); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(src.Path + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	out, err := CollectHermes(context.Background(), s, src)
	if err != nil || out.Observations != 1 || summary(t, s).Observations != 1 || hermesCursor(t, s, src).SourceIdentity == prior.SourceIdentity {
		t.Fatalf("replacement: %+v %v %+v", out, err, summary(t, s))
	}
}
