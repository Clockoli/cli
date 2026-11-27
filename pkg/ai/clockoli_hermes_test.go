//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalHermesReadsCommittedWALMessageMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA wal_autocheckpoint=0",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT)",
		"INSERT INTO messages VALUES (1,'session','user',1795626000.0,'secret prompt')",
		"INSERT INTO messages VALUES (2,'session','assistant',1795626001.0,'secret progress')",
		"INSERT INTO messages VALUES (3,'session','tool',1795626002.0,'secret result')",
		"INSERT INTO messages VALUES (4,'session','system',1795626003.0,'secret system')",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := readHermesMessages(context.Background(), path, time.Unix(1795626000, 0))
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	if rows[1].Role != "assistant" || rows[1].Timestamp.Unix() != 1795626001 || rows[1].ID != "2" {
		t.Fatal(rows[1])
	}
}
