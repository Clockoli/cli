//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/pkg/log"
)

func TestHermesPartialCursorHeartbeatsSurviveSyncAndRetry(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HERMES_HOME", root)
	t.Setenv("WAKATIME_HOME", t.TempDir())
	db, err := sql.Open("sqlite", filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL, input_tokens INTEGER, padding TEXT)",
		"INSERT INTO sessions VALUES ('first',1795626000,11,'small')",
		"INSERT INTO sessions VALUES ('second',1795626010,23,'" + strings.Repeat("x", 16384) + "')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	ctx := log.ToContext(context.Background(), log.New(&logs))
	ctx = aiSQLiteBudgetContext(ctx)
	ctx.Value(aiSQLiteBudgetKey{}).(*aiSQLiteBudget).bytes = aiSQLiteByteLimit - 8192
	first, err := (localHermes{}).Parse(ctx)
	if err == nil || len(first) != 1 || first[0].AIInputTokens != 11 {
		t.Fatalf("partial parse: count=%d err=%v", len(first), err)
	}
	collected := collectAIParserHeartbeats(ctx, nil, Hermes{}, first, err, nil, nil)
	if len(collected) != 1 || !strings.Contains(logs.String(), "unexpected error") {
		t.Fatalf("sync lost partial heartbeat or warning: count=%d warning=%v", len(collected), strings.Contains(logs.String(), "unexpected error"))
	}
	if strings.Contains(logs.String(), root) {
		t.Fatal("source path leaked in warning")
	}
	second, err := (localHermes{}).Parse(aiSQLiteBudgetContext(context.Background()))
	if err != nil || len(second) != 1 || second[0].AIInputTokens != 23 {
		t.Fatalf("resume: count=%d err=%v", len(second), err)
	}
	if len(append(collected, second...)) != 2 {
		t.Fatal("unexpected duplicate after resume")
	}
}

func TestHermesUnreadableTableReportsPartial(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HERMES_HOME", root)
	t.Setenv("WAKATIME_HOME", t.TempDir())
	db, err := sql.Open("sqlite", filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL, input_tokens INTEGER)",
		"INSERT INTO sessions VALUES ('good',1795626000,7)",
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, timestamp REAL, role TEXT)",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	beats, err := parseGenericAISQLite(context.Background(), genericAIProvider{
		parser: Hermes{}, sqliteRoots: []string{filepath.Join(root, "state.db")},
		sqliteTables: []string{"sessions", "messages"}, sqliteEvents: hermesSQLiteEvents,
		sqliteQuery: func(table, projection string, after time.Time) (string, []any) {
			if table == "messages" {
				return "SELECT missing_column FROM messages", nil
			}
			return hermesSQLiteQuery(table, projection, after)
		},
	})
	if err == nil || len(beats) != 1 || beats[0].AIInputTokens != 7 {
		t.Fatalf("unreadable table reported complete or discarded valid rows: count=%d err=%v", len(beats), err)
	}
}

func TestAIParserErrorRollsBackTrackedFileCheckpoint(t *testing.T) {
	before := &parserCheckpoint{Cutoff: time.Unix(1795626000, 0)}
	checkpoints := &syncCheckpoints{Parsers: map[string]*parserCheckpoint{
		(Hermes{}).Name(): {Cutoff: time.Unix(1795626010, 0)},
	}}
	parsed := Heartbeats{{AIInputTokens: 9}}
	got := collectAIParserHeartbeats(context.Background(), nil, Hermes{}, parsed, errors.New("synthetic read failure"), before, checkpoints)
	if len(got) != 0 || checkpoints.Parsers[(Hermes{}).Name()] != before {
		t.Fatal("tracked parser must retry instead of accepting partial output")
	}
}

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
	// Reading the live WAL must leave the writer able to append committed rows.
	if _, err := db.Exec("INSERT INTO messages VALUES (5,'session','assistant',1795626004.0,'later secret')"); err != nil {
		t.Fatal(err)
	}
	rows, err = readHermesMessages(context.Background(), path, time.Unix(1795626000, 0))
	if err != nil || len(rows) != 4 || rows[3].ID != "5" {
		t.Fatalf("committed WAL update invisible after metadata read: count=%d err=%v", len(rows), err)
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

func TestHermesMetadataAvoidsSQLSortAndPreservesUIDFirstOccurrence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, message_uid TEXT)",
		"CREATE INDEX messages_by_session_time ON messages (session_id, timestamp)",
		"INSERT INTO messages VALUES (10,'a','assistant',1795626002,'shared')",
		"INSERT INTO messages VALUES (4,'z','user',1795626001,'shared')",
		"INSERT INTO messages VALUES (8,'b','tool',1795626001,'unique')",
		"INSERT INTO messages VALUES (3,'c','user',1795626001,'tie')",
		"INSERT INTO messages VALUES (2,'d','user',1795626001,'tie')",
		"INSERT INTO messages VALUES (1,'e','user',1795625999,'old')",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	query, args := hermesMetadataQuery(time.Unix(1795626000, 0), true)
	plan, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	for plan.Next() {
		var id, parent, unused int
		var detail string
		if err := plan.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "USE TEMP B-TREE") {
			t.Fatalf("metadata query requires temp SQL sort: %s", detail)
		}
	}
	if err := plan.Err(); err != nil {
		t.Fatal(err)
	}
	plan.Close()
	rows, err := readHermesMessages(context.Background(), path, time.Unix(1795626000, 0))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	if want := []string{"2", "4", "8"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("ordered first occurrence IDs = %v, want %v", ids, want)
	}
}

func TestHermesParserReportsBudgetTimeout(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HERMES_HOME", root)
	db, err := sql.Open("sqlite", filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := aiSQLiteBudgetWithTimeout(aiSQLiteBudgetContext(context.Background()), time.Nanosecond)
	_, err = (localHermes{}).Parse(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("budget exhaustion reported complete: %v", err)
	}
}

func TestLocalHermesMessagesReportsPartialOnUnreadableStore(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HERMES_HOME", root)
	path := filepath.Join(root, "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages VALUES (1,'ok','user',1795626000)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := os.MkdirAll(filepath.Join(root, "profiles", "broken"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "profiles", "broken", "state.db"), []byte("not sqlite"), 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := LocalHermesMessages(context.Background(), time.Unix(1795626000, 0))
	if err == nil || len(rows) != 1 || rows[0].ID != "1" {
		t.Fatalf("partial scan must return rows and error: count=%d err=%v", len(rows), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = LocalHermesMessages(ctx, time.Time{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan reported complete: %v", err)
	}
}
