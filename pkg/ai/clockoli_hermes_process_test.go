//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHermesBackgroundNativeReceipts(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE messages (id INTEGER PRIMARY KEY,session_id,role,timestamp,tool_name,tool_call_id,tool_calls,display_kind,content)`)
	exec(`INSERT INTO messages VALUES (1,'s','user',100,NULL,NULL,NULL,NULL,'launch'),(80,'s','user',200,NULL,NULL,NULL,'process_complete','late notification'),(81,'s','user',205,NULL,NULL,NULL,NULL,'new instruction'),(2,'other','user',100,NULL,NULL,NULL,NULL,'another task')`)
	launch := func(i int, session, call, process string, at int) {
		exec("INSERT INTO messages VALUES (?,?, 'assistant',?,NULL,NULL,?,NULL,NULL)", i, session, at, fmt.Sprintf(`[{"id":%q,"function":{"name":"terminal"}}]`, call))
		exec("INSERT INTO messages VALUES (?,?,'tool',?,'terminal',?,NULL,NULL,?)", i+1, session, at+1, call, fmt.Sprintf(`{"session_id":%q,"exit_code":0,"output":"Background process started"}`, process))
	}
	launch(3, "s", "a", "proc_a", 110)
	launch(5, "s", "b", "proc_b", 112)
	launch(7, "s", "c", "proc_pending", 113)
	launch(9, "s", "d", "proc_collision", 116)
	launch(11, "s", "e", "proc_collision", 117)
	launch(13, "other", "outside", "proc_a", 110)
	exec(`INSERT INTO messages VALUES (15,'s','tool',111,'terminal','a',NULL,NULL,'{"session_id":"proc_a","exit_code":0,"output":"Background process started"}')`)
	dir := t.TempDir()
	receipts := filepath.Join(dir, "logs", "process-results")
	if err := os.MkdirAll(receipts, 0700); err != nil {
		t.Fatal(err)
	}
	receipt := func(id, reason string, at, done, exit int) {
		t.Helper()
		name := filepath.Join(receipts, id+".json")
		if err := os.WriteFile(name, []byte(fmt.Sprintf(`{"id":%q,"parent_session_id":"s","started_at":%d,"exit_code":%d,"completion_reason":%q}`, id, at, exit, reason)), 0600); err != nil {
			t.Fatal(err)
		}
		ts := time.Unix(int64(done), 0)
		if err := os.Chtimes(name, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	receipt("proc_a", "exited", 110, 160, 1)
	receipt("proc_b", "killed", 112, 170, -15)
	receipt("proc_collision", "exited", 116, 160, 0)
	get := func(id int64, sid string, cutoff int64) []HermesInterval {
		t.Helper()
		m := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: id, SessionID: sid, Timestamp: time.Unix(100, 0)}}
		v, err := hermesBackground(ctx, tx, filepath.Join(dir, "state.db"), m, time.Unix(cutoff, 0))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := get(1, "s", 150)
	got := get(1, "s", 250)
	again := get(1, "s", 250)
	if len(before) != 3 || before[0].End != 0 || len(got) != 3 || got[0].Start != 110000 || got[0].End != 160000 ||
		got[1].Start != 112000 || got[1].End != 170000 || got[2].End != 0 || again[0].Background != got[0].Background {
		t.Fatalf("unexpected lifecycles: %+v %+v %+v", before, got, again)
	}
	if other := get(2, "other", 250); len(other) != 1 || other[0].End != 0 {
		t.Fatalf("foreign owner inherited receipt: %+v", other)
	}
}
