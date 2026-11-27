//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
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

func TestLocalHermesMessagesDeduplicatesCompressionHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL, ended_at REAL, last_activity_at REAL)",
		"INSERT INTO sessions VALUES ('parent',1795626000,1795626001,1795626001)",
		"INSERT INTO sessions VALUES ('child',1795626001,NULL,1795626003)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, message_uid TEXT)",
		"INSERT INTO messages VALUES (1,'parent','user',1795626000,'shared-uid')",
		"INSERT INTO messages VALUES (2,'child','user',1795626000,'shared-uid')",
		"INSERT INTO messages VALUES (3,'child','assistant',1795626002,'child-uid')",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := readHermesMessages(context.Background(), path, time.Unix(1795626000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != "1" || rows[1].ID != "3" {
		t.Fatalf("compression copies counted as distinct messages: %v", rows)
	}
}

func TestHermesRecentQueryUsesMessageCutoff(t *testing.T) {
	cutoff := time.Unix(1795626000, 0)
	query, args := hermesSQLiteQuery("messages", "id, role", cutoff)
	if !strings.Contains(query, "session_id IN (SELECT DISTINCT session_id FROM messages WHERE timestamp >= ? ORDER BY session_id)") ||
		!strings.Contains(query, "timestamp >= ?") ||
		!strings.Contains(query, "CASE WHEN role = 'user' THEN content END AS content") || len(args) != 2 {
		t.Fatalf("recent messages would require a whole-history scan: query=%q args=%v", query, args)
	}
	for _, arg := range args {
		if arg != float64(cutoff.Unix()) {
			t.Fatalf("cutoff mismatch: %v", args)
		}
	}
}

func TestHermesRecentQueryIncludesMessagesWithStaleSessionActivity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL, ended_at REAL, last_activity_at REAL)",
		"INSERT INTO sessions VALUES ('old',1795000000,NULL,1795000000)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT, tool_name TEXT, tool_calls TEXT)",
		"CREATE INDEX messages_by_session_time ON messages (session_id, timestamp)",
		"INSERT INTO messages VALUES (1,'old','user',1795626001,'synthetic',NULL,NULL)",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	query, args := hermesSQLiteQuery("messages", "*", time.Unix(1795626000, 0))
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("recent message excluded by stale session activity: %v", rows.Err())
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	messages, err := readHermesMessages(context.Background(), path, time.Unix(1795626000, 0))
	if err != nil || len(messages) != 1 || messages[0].Role != "user" {
		t.Fatalf("metadata reader excluded recent message in old session: count=%d err=%v", len(messages), err)
	}
}
