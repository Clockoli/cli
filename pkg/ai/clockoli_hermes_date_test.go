//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestHermesDateCandidateIndexPlanAndStaleSession(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL, last_activity_at REAL)",
		"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"INSERT INTO sessions VALUES ('stale',100,100)",
		"INSERT INTO messages VALUES (1,'stale','user',201)")
	defer db.Close()
	var plan string
	if err := db.QueryRow("EXPLAIN QUERY PLAN SELECT session_id FROM messages INDEXED BY idx_messages_session WHERE timestamp>=200 AND timestamp<210").Scan(new(int), new(int), new(int), &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "SCAN") {
		t.Fatalf("expected full index scan, got %q", plan)
	}
	err := StreamLocalHermesDateRange(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), nil, nil, nil)
	if !errors.Is(err, ErrLocalHermesInvalidMetadata) {
		t.Fatalf("stale session without timestamp-leading index cannot be complete: %v", err)
	}
	if _, err := db.Exec("CREATE INDEX idx_messages_timestamp ON messages(timestamp)"); err != nil {
		t.Fatal(err)
	}
	var got []LocalHermesDateMessage
	err = StreamLocalHermesDateRange(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), nil, func(rows []LocalHermesDateMessage) error { got = append(got, rows...); return nil }, nil)
	if err != nil || len(got) != 1 || got[0].SessionID != "stale" {
		t.Fatalf("indexed stale candidate: rows=%d err=%v", len(got), err)
	}
	if err := db.QueryRow("EXPLAIN QUERY PLAN SELECT session_id FROM messages INDEXED BY idx_messages_timestamp WHERE timestamp>=200 AND timestamp<210").Scan(new(int), new(int), new(int), &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "SEARCH") || !strings.Contains(plan, "timestamp") {
		t.Fatalf("candidate must range-seek timestamp: %q", plan)
	}
	rows, err := db.Query("EXPLAIN QUERY PLAN SELECT id,session_id,timestamp FROM messages INDEXED BY idx_messages_timestamp WHERE timestamp>=? AND timestamp<? AND (timestamp>? OR (timestamp=? AND id>?)) ORDER BY timestamp,id LIMIT ?", 200, 210, 0, 0, 0, 257)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(new(int), new(int), new(int), &plan); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(plan, "SCAN") || strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("unbounded page plan: %q", plan)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("EXPLAIN QUERY PLAN SELECT id FROM messages INDEXED BY idx_messages_session WHERE session_id=? AND timestamp=? AND id=?", "stale", 201, 1).Scan(new(int), new(int), new(int), &plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "SEARCH") || !strings.Contains(plan, "session_id") {
		t.Fatalf("per-session message must seek: %q", plan)
	}
}

func TestReadLocalHermesDatePageSameTimestampAndOldSession(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"PRAGMA journal_mode=WAL",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL, last_activity_at REAL)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT)",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"CREATE INDEX idx_messages_timestamp ON messages(timestamp)",
		"INSERT INTO sessions VALUES ('old',100,100)")
	defer db.Close()
	for i := 1; i <= 300; i++ {
		if _, err := db.Exec("INSERT INTO messages VALUES (?,'old','user',201,?)", i, fmt.Sprintf("request %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	var cursor LocalHermesDateCursor
	seen := map[int64]bool{}
	for page := 0; page < 3; page++ {
		rows, owners, next, done, err := ReadLocalHermesDatePage(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), cursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > localHermesMaxPageSize || len(owners) != 1 {
			t.Fatalf("page %d rows=%d owners=%d", page, len(rows), len(owners))
		}
		for _, r := range rows {
			if seen[r.ID] || r.SessionID != "old" || r.UserContent == "" {
				t.Fatalf("invalid duplicate or missing row %d", r.ID)
			}
			seen[r.ID] = true
		}
		cursor = next
		if done {
			break
		}
	}
	if len(seen) != 300 {
		t.Fatalf("incomplete page sweep: %d", len(seen))
	}
}

func TestReadLocalHermesDatePageRejectsNonOrderedIndex(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"CREATE INDEX idx_messages_timestamp_session ON messages(timestamp,session_id)",
		"INSERT INTO sessions VALUES ('s')",
		"INSERT INTO messages VALUES (1,'s','user',201)")
	defer db.Close()
	_, _, _, _, err := ReadLocalHermesDatePage(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), LocalHermesDateCursor{})
	if !errors.Is(err, ErrLocalHermesInvalidMetadata) {
		t.Fatalf("non-ordered cursor index accepted: %v", err)
	}
}

func TestReadLocalHermesDatePageRejectsPartialCandidateIndex(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"CREATE INDEX idx_messages_timestamp_partial ON messages(timestamp) WHERE role='user'",
		"INSERT INTO sessions VALUES ('s')",
		"INSERT INTO messages VALUES (1,'s','assistant',201)")
	defer db.Close()
	_, _, _, _, err := ReadLocalHermesDatePage(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), LocalHermesDateCursor{})
	if !errors.Is(err, ErrLocalHermesInvalidMetadata) {
		t.Fatalf("partial index would omit assistant: %v", err)
	}
}

func TestStreamLocalHermesDateRangeReconcilesOldSessionAndMutations(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL, last_activity_at REAL, input_tokens INTEGER, title TEXT, cwd TEXT, git_repo_root TEXT, git_branch TEXT, parent_session_id TEXT)",
		"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, message_uid TEXT, content TEXT, display_kind TEXT, _compressed_summary INTEGER)",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"CREATE INDEX idx_messages_timestamp ON messages(timestamp)",
		"INSERT INTO sessions VALUES ('old',100,100,9,'legacy','/fixture','/repo','main',NULL),('new',200,200,3,'fresh',NULL,NULL,NULL,'old')",
		"INSERT INTO messages VALUES (1,'old','user',150,'u','first',NULL,0),(2,'old','assistant',201,'a','answer',NULL,0),(3,'new','user',202,'b','other','relay',1)")
	defer db.Close()
	start, end := time.Unix(200, 0), time.Unix(210, 0)
	read := func(prior []int64) ([]LocalHermesDateMessage, []LocalHermesSessionRow) {
		t.Helper()
		var got []LocalHermesDateMessage
		var sessions []LocalHermesSessionRow
		err := StreamLocalHermesDateRange(context.Background(), path, start, end, prior, func(page []LocalHermesDateMessage) error { got = append(got, page...); return nil }, func(page []LocalHermesSessionRow) error { sessions = append(sessions, page...); return nil })
		if err != nil {
			t.Fatal(err)
		}
		return got, sessions
	}
	first, sessions := read(nil)
	if len(first) != 2 || len(sessions) != 2 {
		t.Fatalf("old session omitted: rows=%d sessions=%d", len(first), len(sessions))
	}
	byID := map[int64]LocalHermesDateMessage{}
	for _, row := range first {
		byID[row.ID] = row
	}
	if byID[2].SessionID != "old" || byID[3].SessionID != "new" {
		t.Fatal("old-session recent message omitted")
	}
	if !sessions[0].InputTokens.Valid && !sessions[1].InputTokens.Valid {
		t.Fatal("lost usage")
	}
	if byID[2].UserContent != "" || byID[3].UserContent != "" || byID[3].DisplayKind.String != "relay" || byID[3].CompressedSummary.Int64 != 1 {
		t.Fatal("role-separated transient content or provenance missing")
	}
	foundContext := false
	for _, s := range sessions {
		if s.ID == "old" && s.Title.String == "legacy" && s.GitBranch.String == "main" && s.CWD.Valid && s.InputTokens.Int64 == 9 {
			foundContext = true
		}
	}
	if !foundContext {
		t.Fatal("old session context or cumulative usage missing")
	}
	if _, err := db.Exec("UPDATE messages SET content='edited' WHERE id=2; DELETE FROM messages WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	second, _ := read([]int64{2, 3})
	changed := map[int64]LocalHermesDateMessage{}
	for _, row := range second {
		changed[row.ID] = row
	}
	if len(second) != 2 || changed[2].ContentDigest == byID[2].ContentDigest || !changed[3].Deleted {
		t.Fatal("edit/deletion lost")
	}
}

func TestStreamLocalHermesDateRangePinnedWAL(t *testing.T) {
	db, path := hermesPageTestDB(t, "PRAGMA journal_mode=WAL", "CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL)", "CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"CREATE INDEX idx_messages_timestamp ON messages(timestamp)", "INSERT INTO sessions VALUES ('s',200)", "INSERT INTO messages VALUES (1,'s','user',201)")
	defer db.Close()
	var ids []int64
	err := StreamLocalHermesDateRange(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), nil, func(p []LocalHermesDateMessage) error {
		for _, v := range p {
			ids = append(ids, v.ID)
		}
		if len(ids) == 1 {
			_, e := db.Exec("INSERT INTO messages VALUES (2,'s','user',202)")
			return e
		}
		return nil
	}, nil)
	if err != nil || len(ids) != 1 {
		t.Fatalf("pinned WAL: count=%d err=%v", len(ids), err)
	}
	ids = nil
	err = StreamLocalHermesDateRange(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), nil, func(p []LocalHermesDateMessage) error {
		for _, v := range p {
			ids = append(ids, v.ID)
		}
		return nil
	}, nil)
	if err != nil || len(ids) != 2 {
		t.Fatalf("next WAL sweep: count=%d err=%v", len(ids), err)
	}
}

func TestStreamLocalHermesDateRangeMissingIndexFailsClosed(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"INSERT INTO sessions VALUES ('s')",
		"INSERT INTO messages VALUES (1,'s','user',201)")
	defer db.Close()
	called := false
	err := StreamLocalHermesDateRange(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), nil,
		func([]LocalHermesDateMessage) error { called = true; return nil }, nil)
	if err == nil || called {
		t.Fatal("missing composite index must not publish")
	}
}

func TestStreamLocalHermesDateRangeOutsideWindowTombstone(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"CREATE INDEX idx_messages_timestamp ON messages(timestamp)",
		"INSERT INTO sessions VALUES ('s')",
		"INSERT INTO messages VALUES (7,'s','user',199)")
	defer db.Close()
	var got []LocalHermesDateMessage
	err := StreamLocalHermesDateRange(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), []int64{7},
		func(page []LocalHermesDateMessage) error { got = append(got, page...); return nil }, nil)
	if err != nil || len(got) != 1 || got[0].ID != 7 || !got[0].Deleted {
		t.Fatal("moved row not reconciled")
	}
}

func TestStreamLocalHermesDateRangeOversizedTextFailsClosed(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT)",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"CREATE INDEX idx_messages_timestamp ON messages(timestamp)",
		"INSERT INTO sessions VALUES ('s')")
	defer db.Close()
	if _, err := db.Exec("INSERT INTO messages VALUES (1,'s','user',201,?)", strings.Repeat("x", localHermesMaxFieldBytes+1)); err != nil {
		t.Fatal(err)
	}
	called := false
	err := StreamLocalHermesDateRange(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), nil,
		func([]LocalHermesDateMessage) error { called = true; return nil }, nil)
	if err == nil || called {
		t.Fatal("oversized content must fail before callback")
	}
}

func TestStreamLocalHermesDateRangeDoesNotMutateSource(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"PRAGMA journal_mode=WAL",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT)",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"CREATE INDEX idx_messages_timestamp ON messages(timestamp)",
		"INSERT INTO sessions VALUES ('s')",
		"INSERT INTO messages VALUES (1,'s','user',201,'direct request')")
	defer db.Close()
	before := map[string][32]byte{}
	for _, name := range []string{path, path + "-wal"} {
		b, e := os.ReadFile(name)
		if e != nil {
			t.Fatal(e)
		}
		before[name] = sha256.Sum256(b)
	}
	var projected []LocalHermesDateMessage
	err := StreamLocalHermesDateRange(context.Background(), path, time.Unix(200, 0), time.Unix(210, 0), nil,
		func(page []LocalHermesDateMessage) error { projected = append(projected, page...); return nil }, nil)
	if err != nil || len(projected) != 1 || projected[0].UserContent != "direct request" {
		t.Fatal("direct user projection unavailable")
	}
	for name, old := range before {
		b, e := os.ReadFile(name)
		if e != nil {
			t.Fatal(e)
		}
		if sha256.Sum256(b) != old {
			t.Fatal("read mutated source main or WAL")
		}
	}
}
