//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func hermesPageTestDB(t *testing.T, statements ...string) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, stmt := range append([]string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0"}, statements...) {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return db, path
}

func TestLocalHermesMessagePagesBoundedWALAndRepeatedSweep(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, message_uid TEXT, content TEXT, tool_calls TEXT)",
		"INSERT INTO messages VALUES (1,'s','user',1795626000,'u1','private prompt','private args')",
		"INSERT INTO messages VALUES (3,'s','assistant',1795626001,NULL,'private response',NULL)",
		"INSERT INTO messages VALUES (5,'s','tool',1795626002,'u5','private result',NULL)")
	rows, next, upper, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 2)
	if err != nil || done || next != 3 || upper != 5 || len(rows) != 2 {
		t.Fatalf("first page ids/cursor/bound = %v %d %d %t: %v", rows, next, upper, done, err)
	}
	if rows[0].ID != 1 || rows[0].MessageUID != "u1" || rows[1].MessageUID != "" || rows[0].Timestamp.Unix() != 1795626000 {
		t.Fatalf("metadata = %+v", rows)
	}
	if strings.Contains(strings.ToLower(strings.Join([]string{rows[0].SessionID, rows[0].Role, rows[0].MessageUID}, " ")), "private") {
		t.Fatal("private content leaked")
	}
	if _, err := db.Exec("UPDATE messages SET role='assistant', timestamp=1795626010 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO messages VALUES (6,'s','assistant',1795626011,NULL,'later private',NULL)"); err != nil {
		t.Fatal(err)
	}
	rows, next, bound, done, err := ReadLocalHermesMessagePage(context.Background(), path, next, upper, 2)
	if err != nil || !done || next != 5 || bound != upper || len(rows) != 1 || rows[0].ID != 5 {
		t.Fatalf("bounded page: %v %d %d %t %v", rows, next, bound, done, err)
	}
	rows, next, upper, done, err = ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 2)
	if err != nil || done || next != 3 || upper != 6 || rows[0].Role != "assistant" || rows[0].Timestamp.Unix() != 1795626010 {
		t.Fatalf("resweep missed old update: %v %d %d %t %v", rows, next, upper, done, err)
	}
	rows, next, _, done, err = ReadLocalHermesMessagePage(context.Background(), path, next, upper, 2)
	if err != nil || !done || next != 6 || !reflect.DeepEqual([]int64{rows[0].ID, rows[1].ID}, []int64{5, 6}) {
		t.Fatalf("resweep tail: %v %d %t %v", rows, next, done, err)
	}
}

func TestLocalHermesMessagePagesWithoutOptionalUIDAndBadRows(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT)",
		"INSERT INTO messages VALUES (1,'s','user',1795626000,'private')",
		"INSERT INTO messages VALUES (2,'s','tool',NULL,'private')")
	rows, next, upper, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 1)
	if err != nil || done || next != 1 || upper != 2 || len(rows) != 1 || rows[0].MessageUID != "" {
		t.Fatalf("optional uid: %v %d %d %t %v", rows, next, upper, done, err)
	}
	rows, next, _, done, err = ReadLocalHermesMessagePage(context.Background(), path, next, upper, 1)
	if err == nil || done || rows != nil || next != 1 {
		t.Fatalf("null timestamp silently advanced: %v %d %t %v", rows, next, done, err)
	}
	if _, err := db.Exec("UPDATE messages SET timestamp='invalid' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	rows, next, _, done, err = ReadLocalHermesMessagePage(context.Background(), path, 1, upper, 1)
	if err == nil || done || rows != nil || next != 1 {
		t.Fatalf("malformed timestamp silently advanced: %v %d %t %v", rows, next, done, err)
	}
	if _, err := db.Exec("DROP TABLE messages"); err != nil {
		t.Fatal(err)
	}
	rows, next, _, done, err = ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 1)
	if err == nil || done || rows != nil || next != 0 {
		t.Fatalf("missing table accepted: %v %d %t %v", rows, next, done, err)
	}
}

func TestLocalHermesSessionPagesNullableUsageAndWALUpdates(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, started_at REAL, input_tokens INTEGER, cache_write_tokens INTEGER, cache_read_tokens INTEGER, output_tokens INTEGER, reasoning_tokens INTEGER, project_path TEXT)",
		"INSERT INTO sessions VALUES ('a',1795626000,1,NULL,0,4,2,'private path')",
		"INSERT INTO sessions VALUES ('b',1795626001,2,3,4,5,6,'private path')")
	rows, next, upper, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
	if err != nil || done || next != "a" || upper != "b" || len(rows) != 1 {
		t.Fatalf("first page: %v %q %q %t %v", rows, next, upper, done, err)
	}
	if rows[0].InputTokens.Int64 != 1 || rows[0].CacheWriteTokens.Valid || !rows[0].CacheReadTokens.Valid || rows[0].CacheReadTokens.Int64 != 0 || rows[0].ReasoningTokens.Int64 != 2 {
		t.Fatalf("nullable usage: %+v", rows[0])
	}
	if _, err := db.Exec("UPDATE sessions SET input_tokens=11 WHERE id='a'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO sessions VALUES ('c',1795626002,7,NULL,NULL,NULL,NULL,'private path')"); err != nil {
		t.Fatal(err)
	}
	rows, next, bound, done, err := ReadLocalHermesSessionPage(context.Background(), path, next, upper, 1)
	if err != nil || !done || next != "b" || bound != upper || len(rows) != 1 || rows[0].ID != "b" {
		t.Fatalf("bounded tail: %v %q %q %t %v", rows, next, bound, done, err)
	}
	rows, _, upper, done, err = ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
	if err != nil || done || upper != "c" || rows[0].InputTokens.Int64 != 11 {
		t.Fatalf("late update unseen: %v %q %t %v", rows, upper, done, err)
	}
}

func TestLocalHermesSessionPagesSparseSchemaAndBadUsage(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, input_tokens INTEGER)",
		"INSERT INTO sessions VALUES ('a',NULL)",
		"INSERT INTO sessions VALUES ('b','invalid')")
	rows, next, upper, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
	if err != nil || done || next != "a" || upper != "b" || rows[0].InputTokens.Valid || rows[0].OutputTokens.Valid || rows[0].StartedAt.Valid {
		t.Fatalf("sparse schema: %v %q %q %t %v", rows, next, upper, done, err)
	}
	rows, next, _, done, err = ReadLocalHermesSessionPage(context.Background(), path, next, upper, 1)
	if err == nil || rows != nil || done || next != "a" {
		t.Fatalf("malformed usage accepted: %v %q %t %v", rows, next, done, err)
	}
	if _, err := db.Exec("UPDATE sessions SET input_tokens=0 WHERE id='b'"); err != nil {
		t.Fatal(err)
	}
	rows, next, _, done, err = ReadLocalHermesSessionPage(context.Background(), path, "a", upper, 1)
	if err != nil || !done || !rows[0].InputTokens.Valid || rows[0].InputTokens.Int64 != 0 || next != "b" {
		t.Fatalf("repaired usage: %v %q %t %v", rows, next, done, err)
	}
}

func TestLocalHermesPagesCancellationAndInputValidation(t *testing.T) {
	_, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if rows, next, _, done, err := ReadLocalHermesMessagePage(ctx, path, 0, 0, 1); !errors.Is(err, context.Canceled) || rows != nil || next != 0 || done {
		t.Fatalf("cancelled message page: %v %d %t %v", rows, next, done, err)
	}
	if rows, next, _, done, err := ReadLocalHermesSessionPage(ctx, path, "", "", 1); !errors.Is(err, context.Canceled) || rows != nil || next != "" || done {
		t.Fatalf("cancelled session page: %v %q %t %v", rows, next, done, err)
	}
	for _, args := range [][3]int64{{-1, 0, 1}, {1, 0, 1}, {2, 1, 1}, {0, 0, 0}} {
		if _, _, _, _, err := ReadLocalHermesMessagePage(context.Background(), path, args[0], args[1], int(args[2])); err == nil {
			t.Fatalf("accepted invalid message cursor %v", args)
		}
	}
	if _, _, _, _, err := ReadLocalHermesSessionPage(context.Background(), path, "b", "a", 1); err == nil {
		t.Fatal("accepted inverted session cursor")
	}
}

func TestLocalHermesPagesCapAndBinarySessionOrder(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY COLLATE NOCASE, input_tokens INTEGER)",
		"INSERT INTO sessions VALUES ('Z', 0), ('a', 1)")
	for id := 1; id <= 300; id++ {
		if _, err := db.Exec("INSERT INTO messages VALUES (?, 's', 'user', 1795626000)", id); err != nil {
			t.Fatal(err)
		}
	}
	rows, next, bound, complete, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 10000)
	if err != nil || len(rows) != 256 || next != 256 || bound != 300 || complete {
		t.Fatalf("message cap: %d %d %d %t %v", len(rows), next, bound, complete, err)
	}
	rows, next, bound, complete, err = ReadLocalHermesMessagePage(context.Background(), path, next, bound, 10000)
	if err != nil || len(rows) != 44 || next != 300 || !complete {
		t.Fatalf("message tail: %d %d %d %t %v", len(rows), next, bound, complete, err)
	}
	sessions, cursor, upper, complete, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
	if err != nil || len(sessions) != 1 || cursor != "Z" || upper != "a" || complete {
		t.Fatalf("binary session first page: %+v %q %q %t %v", sessions, cursor, upper, complete, err)
	}
	sessions, cursor, _, complete, err = ReadLocalHermesSessionPage(context.Background(), path, cursor, upper, 1)
	if err != nil || len(sessions) != 1 || cursor != "a" || !complete {
		t.Fatalf("binary session tail: %+v %q %t %v", sessions, cursor, complete, err)
	}
}

func TestLocalHermesPagesRejectInvalidCountersWithoutAdvancing(t *testing.T) {
	_, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, input_tokens INTEGER)",
		"INSERT INTO sessions VALUES ('a', 1), ('b', -1)")
	rows, cursor, upper, complete, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 2)
	if err == nil || rows != nil || cursor != "" || upper != "" || complete {
		t.Fatalf("negative counters advanced page: %+v %q %q %t %v", rows, cursor, upper, complete, err)
	}
}

func TestLocalHermesMessagePagesRejectOversizedMetadataWithoutAdvancing(t *testing.T) {
	for _, field := range []string{"message_uid", "session_id", "role"} {
		t.Run(field, func(t *testing.T) {
			db, path := hermesPageTestDB(t,
				"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, message_uid TEXT, content TEXT, tool_calls TEXT)")
			for id := 1; id <= 4; id++ {
				session, role, uid := "s", "user", "u"
				if id == 4 {
					switch field {
					case "message_uid":
						uid = strings.Repeat("private-uid", 110000) // over a MiB, in WAL
					case "session_id":
						session = strings.Repeat("private-session", 5000)
					case "role":
						role = strings.Repeat("private-role", 6000)
					}
				}
				if _, err := db.Exec("INSERT INTO messages VALUES (?, ?, ?, 1795626000, ?, 'private content', 'private tool')", id, session, role, uid); err != nil {
					t.Fatal(err)
				}
			}
			rows, next, upper, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 4)
			if err == nil || rows != nil || next != 0 || upper != 0 || done {
				t.Fatalf("oversized %s advanced page: %d %d %t %v", field, next, upper, done, err)
			}
			if strings.Contains(err.Error(), "private") {
				t.Fatalf("metadata appeared in error: %v", err)
			}
			if _, err := db.Exec("UPDATE messages SET session_id='s', role='user', message_uid='u' WHERE id=4"); err != nil {
				t.Fatal(err)
			}
			rows, next, upper, done, err = ReadLocalHermesMessagePage(context.Background(), path, next, upper, 4)
			if err != nil || !done || len(rows) != 4 || next != 4 || upper != 4 {
				t.Fatalf("retry after repair: len=%d next=%d bound=%d done=%t err=%v", len(rows), next, upper, done, err)
			}
		})
	}
}

func TestLocalHermesMessagePagesByteLengthNotRuneCount(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, message_uid TEXT)")
	if _, err := db.Exec("INSERT INTO messages VALUES (1, 's', 'user', 1795626000, ?)", strings.Repeat("é", localHermesMaxFieldBytes/2+1)); err != nil {
		t.Fatal(err)
	}
	rows, next, upper, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 1)
	if err == nil || rows != nil || next != 0 || upper != 0 || done {
		t.Fatalf("multibyte UID advanced page: %d %d %t %v", next, upper, done, err)
	}
}

func TestLocalHermesMessagePagesRejectAggregateMetadataWithoutAdvancing(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, message_uid TEXT)")
	uid := strings.Repeat("u", 60*1024) // individually under the per-field ceiling
	for id := 1; id <= 80; id++ {
		if _, err := db.Exec("INSERT INTO messages VALUES (?, 's', 'user', 1795626000, ?)", id, uid); err != nil {
			t.Fatal(err)
		}
	}
	rows, next, upper, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 80)
	if err == nil || rows != nil || next != 0 || upper != 0 || done {
		t.Fatalf("aggregate metadata advanced page: %d %d %t %v", next, upper, done, err)
	}
}

func TestLocalHermesSessionPagesRejectOversizedIDsWithoutAdvancing(t *testing.T) {
	db, path := hermesPageTestDB(t, "CREATE TABLE sessions (id TEXT PRIMARY KEY, input_tokens INTEGER)")
	for _, id := range []string{"a", "z" + strings.Repeat("private-session", 5000)} {
		if _, err := db.Exec("INSERT INTO sessions VALUES (?, 1)", id); err != nil {
			t.Fatal(err)
		}
	}
	rows, next, upper, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
	if err == nil || rows != nil || next != "" || upper != "" || done || (err != nil && strings.Contains(err.Error(), "private")) {
		t.Fatalf("oversized upper bound advanced/leaked: nextLen=%d upperLen=%d done=%t err=%v", len(next), len(upper), done, err)
	}
	if _, err := db.Exec("DELETE FROM sessions WHERE id > 'a'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO sessions VALUES (?, 1)", "A"+strings.Repeat("private-session", 5000)); err != nil {
		t.Fatal(err)
	}
	rows, next, upper, done, err = ReadLocalHermesSessionPage(context.Background(), path, "", "", 2)
	if err == nil || rows != nil || next != "" || upper != "" || done || (err != nil && strings.Contains(err.Error(), "private")) {
		t.Fatalf("oversized row advanced/leaked: nextLen=%d upperLen=%d done=%t err=%v", len(next), len(upper), done, err)
	}
	if _, err := db.Exec("DELETE FROM sessions WHERE id <> 'a'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO sessions VALUES ('A', 1)"); err != nil {
		t.Fatal(err)
	}
	rows, next, upper, done, err = ReadLocalHermesSessionPage(context.Background(), path, next, upper, 2)
	if err != nil || !done || len(rows) != 2 || next != "a" || upper != "a" || rows[0].ID != "A" {
		t.Fatalf("retry after repair: len=%d next=%q bound=%q done=%t err=%v", len(rows), next, upper, done, err)
	}
}

func TestLocalHermesSessionPagesRejectAggregateIDsWithoutAdvancing(t *testing.T) {
	db, path := hermesPageTestDB(t, "CREATE TABLE sessions (id TEXT PRIMARY KEY, input_tokens INTEGER)")
	prefix := strings.Repeat("s", 60*1024)
	for id := 0; id < 80; id++ {
		if _, err := db.Exec("INSERT INTO sessions VALUES (?, 1)", fmt.Sprintf("%s%03d", prefix, id)); err != nil {
			t.Fatal(err)
		}
	}
	rows, next, upper, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 80)
	if err == nil || rows != nil || next != "" || upper != "" || done {
		t.Fatalf("aggregate IDs advanced page: nextLen=%d upperLen=%d done=%t err=%v", len(next), len(upper), done, err)
	}
}

func TestLocalHermesMessagePageAggregateBoundaryAndExcludedRow(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, message_uid TEXT)")
	uid := strings.Repeat("u", localHermesMaxFieldBytes-2)
	for id := 1; id <= 64; id++ {
		if _, err := db.Exec("INSERT INTO messages VALUES (?, 's', 'r', 1795626000, ?)", id, uid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("INSERT INTO messages VALUES (65, 's', 'r', 1795626000, ?)", strings.Repeat("u", localHermesMaxFieldBytes+1)); err != nil {
		t.Fatal(err)
	}
	rows, next, upper, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 64)
	if err != nil || done || len(rows) != 64 || next != 64 || upper != 65 {
		t.Fatalf("exact 4 MiB page: len=%d next=%d upper=%d done=%t err=%v", len(rows), next, upper, done, err)
	}
	rows, next, upper, done, err = ReadLocalHermesMessagePage(context.Background(), path, next, upper, 64)
	if err == nil || rows != nil || next != 64 || upper != 65 || done {
		t.Fatalf("oversized next page advanced: len=%d next=%d upper=%d done=%t err=%v", len(rows), next, upper, done, err)
	}
}

func TestLocalHermesMessagePageRejectsBeforeProjectingAggregate(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, message_uid TEXT)")
	field := strings.Repeat("x", localHermesMaxFieldBytes)
	for id := 1; id <= localHermesMaxPageSize; id++ {
		if _, err := db.Exec("INSERT INTO messages VALUES (?, ?, ?, 1795626000, ?)", id, field, field, field); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	rows, next, upper, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, localHermesMaxPageSize)
	runtime.ReadMemStats(&after)
	if err == nil || rows != nil || next != 0 || upper != 0 || done {
		t.Fatalf("aggregate advanced: len=%d next=%d upper=%d done=%t err=%v", len(rows), next, upper, done, err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("aggregate rejection Go allocations: %d bytes", allocated)
	if allocated > 2*1024*1024 {
		t.Fatalf("aggregate rejection allocated %d bytes in Go (projected page metadata before rejection)", allocated)
	}
}

func TestLocalHermesSessionPageCountsDynamicTextCountersAndBound(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, input_tokens)")
	for i := 0; i < 64; i++ {
		id := fmt.Sprintf("%s%03d", strings.Repeat("s", localHermesMaxFieldBytes-3), i)
		if _, err := db.Exec("INSERT INTO sessions VALUES (?, ?)", id, strings.Repeat("9", localHermesMaxFieldBytes)); err != nil {
			t.Fatal(err)
		}
	}
	rows, next, upper, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 64)
	if err == nil || rows != nil || next != "" || upper != "" || done {
		t.Fatalf("dynamic counters and bound advanced: len=%d next=%q upper=%q done=%t err=%v", len(rows), next, upper, done, err)
	}
}

func TestLocalHermesSessionPageBoundIncludedAtExactBoundary(t *testing.T) {
	db, path := hermesPageTestDB(t, "CREATE TABLE sessions (id TEXT PRIMARY KEY)")
	for i := 0; i < 64; i++ {
		id := fmt.Sprintf("%s%03d", strings.Repeat("s", localHermesMaxFieldBytes-3), i)
		if _, err := db.Exec("INSERT INTO sessions VALUES (?)", id); err != nil {
			t.Fatal(err)
		}
	}
	rows, next, upper, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 63)
	if err != nil || done || len(rows) != 63 || next != rows[62].ID || len(upper) != localHermesMaxFieldBytes {
		t.Fatalf("bound plus 63 IDs should fit exactly: len=%d nextLen=%d upperLen=%d done=%t err=%v", len(rows), len(next), len(upper), done, err)
	}
	rows, next, upper, done, err = ReadLocalHermesSessionPage(context.Background(), path, "", "", 64)
	if err == nil || rows != nil || next != "" || upper != "" || done {
		t.Fatalf("bound plus 64 IDs exceeded budget: len=%d nextLen=%d upperLen=%d done=%t err=%v", len(rows), len(next), len(upper), done, err)
	}
}
