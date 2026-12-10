//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestHermesSessionDatePageStaleFallback(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL, last_activity_at REAL)",
		"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT)",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"INSERT INTO sessions VALUES ('active',200,202),('stale',100,100)",
		"INSERT INTO messages VALUES (1,'active','user',201,'active request'),(2,'stale','user',203,'late request')")
	defer db.Close()
	var cursor LocalHermesSessionDateCursor
	var ids []int64
	for i := 0; i < 10; i++ {
		rows, _, next, complete, err := ReadLocalHermesSessionDatePage(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), cursor)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			ids = append(ids, row.ID)
			if row.ID == 2 && row.UserContent != "" {
				t.Fatal("fallback projected transcript content")
			}
		}
		if i == 0 && complete {
			t.Fatal("active-session pass cannot prove completeness")
		}
		cursor = next
		if complete {
			break
		}
	}
	if cursor.Phase != "complete" || len(ids) != 2 || ids[0] != 1 || ids[1] != 2 {
		t.Fatalf("stale fallback not reconciled: count=%d phase=%s", len(ids), cursor.Phase)
	}
	var plan string
	if err := db.QueryRow("EXPLAIN QUERY PLAN SELECT id FROM sessions INDEXED BY idx_sessions_effective_activity WHERE COALESCE(last_activity_at,started_at)>=200 LIMIT 1").Scan(new(int), new(int), new(int), &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "SEARCH") {
		t.Fatalf("active sessions not indexed: %s", plan)
	}
	if err := db.QueryRow("EXPLAIN QUERY PLAN SELECT id FROM messages INDEXED BY idx_messages_session WHERE session_id='stale' AND timestamp>=200 AND timestamp<210 LIMIT 1").Scan(new(int), new(int), new(int), &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "SEARCH") {
		t.Fatalf("messages not sought by session: %s", plan)
	}
}
