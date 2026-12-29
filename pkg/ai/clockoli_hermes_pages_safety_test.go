//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

func TestHermesReadersRejectIDsOutsideCursorDomain(t *testing.T) {
	for _, tc := range []struct {
		name, table, invalid string
		message              bool
	}{
		{"message zero", "messages", "0", true},
		{"message negative", "messages", "-2", true},
		{"session null", "sessions", "NULL", false},
		{"session empty", "sessions", "''", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, path := hermesPageTestDB(t, "CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE TABLE sessions (id TEXT PRIMARY KEY)", "INSERT INTO messages VALUES (1,'s','user',1795626000)", "INSERT INTO sessions VALUES ('s')")
			statement := "INSERT INTO sessions VALUES (" + tc.invalid + ")"
			if tc.message {
				statement = "INSERT INTO messages VALUES (" + tc.invalid + ",'s','user',1795626000)"
			}
			if _, err := db.Exec(statement); err != nil {
				t.Fatal(err)
			}
			called := false
			err := StreamLocalHermesSnapshot(context.Background(), path, func([]LocalHermesRow) error { called = true; return nil }, func([]LocalHermesSessionRow) error { called = true; return nil })
			if err == nil {
				t.Fatalf("snapshot silently omitted %s; callback=%t", tc.name, called)
			}
			if tc.message {
				rows, next, bound, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 1)
				if err == nil || rows != nil || next != 0 || bound != 0 || done {
					t.Fatalf("message page: %v %d %d %t %v", rows, next, bound, done, err)
				}
			} else {
				rows, next, bound, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
				if err == nil || rows != nil || next != "" || bound != "" || done {
					t.Fatalf("session page: %v %q %q %t %v", rows, next, bound, done, err)
				}
			}
		})
	}
}

func TestHermesSchemaAggregateLimitsBeforeProjection(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cols  int
		width int
	}{
		{"column count", localHermesMaxSchemaColumns + 1, 4},
		{"column bytes", 2, localHermesMaxSchemaBytes/2 + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cols := []string{"id INTEGER PRIMARY KEY", "session_id TEXT", "role TEXT", "timestamp REAL"}
			for i := 0; i < tc.cols; i++ {
				cols = append(cols, fmt.Sprintf(`"x%04d%s" TEXT`, i, strings.Repeat("z", tc.width)))
			}
			_, path := hermesPageTestDB(t, "CREATE TABLE messages ("+strings.Join(cols, ",")+")")
			rows, next, bound, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 1)
			if err == nil || rows != nil || next != 0 || bound != 0 || done {
				t.Fatalf("unbounded schema accepted: %v %d %d %t %v", rows, next, bound, done, err)
			}
		})
	}
}

func TestHermesContinuationRejectsIDsBelowCursor(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)",
		"INSERT INTO messages VALUES (1,'s','user',1795626000),(2,'s','user',1795626000)",
		"INSERT INTO sessions VALUES ('a'),('b')")
	_, nextMessage, messageBound, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 1)
	if err != nil || done {
		t.Fatalf("message first page: %v", err)
	}
	_, nextSession, sessionBound, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
	if err != nil || done {
		t.Fatalf("session first page: %v", err)
	}
	if _, err := db.Exec("INSERT INTO messages VALUES (0,'s','user',1795626000)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO sessions VALUES ('')"); err != nil {
		t.Fatal(err)
	}
	rows, next, bound, complete, err := ReadLocalHermesMessagePage(context.Background(), path, nextMessage, messageBound, 1)
	if err == nil || rows != nil || next != nextMessage || bound != messageBound || complete {
		t.Fatalf("message continuation: %v %d %d %t %v", rows, next, bound, complete, err)
	}
	sessions, cursor, upper, complete, err := ReadLocalHermesSessionPage(context.Background(), path, nextSession, sessionBound, 1)
	if err == nil || sessions != nil || cursor != nextSession || upper != sessionBound || complete {
		t.Fatalf("session continuation: %v %q %q %t %v", sessions, cursor, upper, complete, err)
	}
}

func TestHermesSchemaOversizedColumnFailsBeforeCallback(t *testing.T) {
	for _, table := range []string{"messages", "sessions"} {
		t.Run(table, func(t *testing.T) {
			db, path := hermesPageTestDB(t, "CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE TABLE sessions (id TEXT PRIMARY KEY)")
			name := strings.Repeat("x", 8*1024*1024)
			if _, err := db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN "%s" TEXT`, table, name)); err != nil {
				t.Fatal(err)
			}
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			called := false
			err := StreamLocalHermesSnapshot(context.Background(), path, func([]LocalHermesRow) error { called = true; return nil }, func([]LocalHermesSessionRow) error { called = true; return nil })
			runtime.ReadMemStats(&after)
			if err == nil || called {
				t.Fatalf("schema accepted/callback: %v %t", err, called)
			}
			if strings.Contains(err.Error(), name[:128]) {
				t.Fatal("column name leaked into error")
			}
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 3*1024*1024 {
				t.Fatalf("schema rejection allocated %d Go bytes", allocated)
			}
			if table == "messages" {
				rows, next, bound, done, err := ReadLocalHermesMessagePage(context.Background(), path, 0, 0, 1)
				if err == nil || rows != nil || next != 0 || bound != 0 || done {
					t.Fatalf("message page: %v %d %d %t %v", rows, next, bound, done, err)
				}
			} else {
				rows, next, bound, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
				if err == nil || rows != nil || next != "" || bound != "" || done {
					t.Fatalf("session page: %v %q %q %t %v", rows, next, bound, done, err)
				}
			}
		})
	}
}
