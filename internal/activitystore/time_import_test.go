//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func timeInput(id string, start, end int64) TimeEntryInput {
	return TimeEntryInput{RecordID: id, TaskKind: "github_issue", TaskID: "url:https://github.com/acme/project/issues/1", TaskURL: "https://github.com/acme/project/issues/1", Repository: "acme/project", UpdatedAt: "2026-01-01T00:00:00Z", StartMS: start, EndMS: end}
}
func timeCount(t *testing.T, s *Store, table string) int64 {
	t.Helper()
	var n int64
	if err := s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func TestTimeImportReconciliation(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	a := timeInput("record-a", 100, 200)
	b := timeInput("record-b", 300, 400)
	r, e := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{a, b}, true)
	if e != nil || r.Added != 2 || r.Revision != 1 || !r.Complete {
		t.Fatalf("initial: %+v %v", r, e)
	}
	if timeCount(t, s, "time_ranges") != 2 {
		t.Fatal("initial ranges missing")
	}
	r, e = s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{b, a}, true)
	if e != nil || r.Revision != 1 || r.Added+r.Changed+r.Deleted != 0 {
		t.Fatalf("retry: %+v %v", r, e)
	}
	a.StartMS = 500
	a.EndMS = 600
	a.UpdatedAt = "2026-01-02T00:00:00Z"
	r, e = s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{a}, false)
	if e != nil || r.Changed != 1 || r.Deleted != 0 || r.Revision != 2 || r.Complete {
		t.Fatalf("partial edit: %+v %v", r, e)
	}
	if timeCount(t, s, "time_ranges") != 3 {
		t.Fatal("old and new intervals not queued")
	}
	r, e = s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{a}, true)
	if e != nil || r.Deleted != 1 || r.Revision != 3 {
		t.Fatalf("delete b: %+v %v", r, e)
	}
	r, e = s.ImportTime(ctx, "repo-1", "human", "user-1", nil, true)
	if e != nil || r.Deleted != 1 || r.Revision != 4 {
		t.Fatalf("empty snapshot: %+v %v", r, e)
	}
	if timeCount(t, s, "time_entries") != 0 || timeCount(t, s, "time_ranges") != 3 {
		t.Fatal("delete didn't retain old ranges")
	}
	r, e = s.ImportTime(ctx, "repo-1", "human", "user-1", nil, true)
	if e != nil || r.Revision != 4 {
		t.Fatalf("empty retry: %+v %v", r, e)
	}
}
func TestTimeImportIsolationPrivacyAndValidation(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	a := timeInput("raw-record-private", 100, 200)
	for _, scope := range [][3]string{{"destination-one", "human", "actor-one"}, {"destination-two", "human", "actor-one"}, {"destination-one", "agent", "actor-one"}, {"destination-one", "human", "actor-two"}} {
		if _, e := s.ImportTime(ctx, scope[0], scope[1], scope[2], []TimeEntryInput{a}, true); e != nil {
			t.Fatal(e)
		}
	}
	if timeCount(t, s, "time_entries") != 4 {
		t.Fatal("scope collision")
	}
	if r, e := s.ImportTime(ctx, "destination-one", "human", "actor-one", nil, true); e != nil || r.Deleted != 1 || timeCount(t, s, "time_entries") != 3 {
		t.Fatalf("cross-scope deletion: %+v %v", r, e)
	}
	for _, bad := range []TimeEntryInput{func() TimeEntryInput { x := a; x.TaskURL = "file:///invalid"; return x }(), func() TimeEntryInput { x := a; x.EndMS = 99; return x }(), func() TimeEntryInput { x := a; x.UpdatedAt = "bogus"; return x }(), func() TimeEntryInput { x := a; x.Repository = "invalid\nrepo"; return x }()} {
		bad.RecordID = "invalid-distinct-record"
		if _, e := s.ImportTime(ctx, "destination-one", "human", "actor-one", []TimeEntryInput{a, bad}, true); e == nil {
			t.Fatal("invalid batch accepted")
		}
	}
	if _, e := s.ImportTime(ctx, "destination-one", "", "actor-one", []TimeEntryInput{a}, true); e == nil {
		t.Fatal("empty actor accepted")
	}
	if _, e := s.ImportTime(ctx, "destination-one", "human", "actor-one", []TimeEntryInput{a, a}, true); e == nil {
		t.Fatal("duplicate record accepted")
	}
	if timeCount(t, s, "time_entries") != 3 {
		t.Fatal("invalid batch mutated state")
	}
	for _, table := range []string{"time_scopes", "time_entries", "time_ranges"} {
		rows, e := s.db.Query("SELECT sql FROM sqlite_master WHERE name=?", table)
		if e != nil {
			t.Fatal(e)
		}
		for rows.Next() {
			var schema string
			rows.Scan(&schema)
			if strings.Contains(schema, "raw_record") || strings.Contains(schema, "task_url") {
				t.Fatalf("raw field in %s", schema)
			}
		}
		rows.Close()
	}
	var raw string
	if e := s.db.QueryRow("SELECT group_concat(id||scope_id||task_id||repo_id) FROM time_entries").Scan(&raw); e != nil || strings.Contains(raw, "private") || strings.Contains(raw, "acme") {
		t.Fatalf("raw IDs persisted: %v", e)
	}
}
func TestTimeImportNonIssueAndZeroLengthAndStableTaskID(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	entry := timeInput("record-a", 100, 100)
	entry.TaskKind = "url"
	entry.TaskID = "provider:stable-task"
	entry.TaskURL = "https://example.test/tasks/old"
	entry.Repository = ""
	if r, err := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{entry}, true); err != nil || r.Added != 1 {
		t.Fatalf("valid zero-length non-issue record rejected: %+v %v", r, err)
	}
	var before string
	if err := s.db.QueryRow(`SELECT task_id FROM time_entries`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	entry.TaskURL = "https://example.test/tasks/new"
	entry.UpdatedAt = "2026-01-02T00:00:00Z"
	if r, err := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{entry}, true); err != nil || r.Changed != 1 {
		t.Fatalf("task URL edit rejected: %+v %v", r, err)
	}
	var after, repo string
	if err := s.db.QueryRow(`SELECT task_id,repo_id FROM time_entries`).Scan(&after, &repo); err != nil || before != after || repo != "" {
		t.Fatal("immutable task identity changed with URL or inferred a repository")
	}
}

func TestTimeImportPersistsCompleteScopeEvenWhenEmptyAndNoop(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	r, err := s.ImportTime(ctx, "repo", "human", "actor", nil, true)
	if err != nil || !r.Complete || r.Revision != 1 {
		t.Fatalf("empty complete snapshot was not committed: %+v %v", r, err)
	}
	var revision, completeRevision, latestComplete int64
	read := func() {
		t.Helper()
		if err := s.db.QueryRow(`SELECT revision,last_complete_revision,last_import_complete FROM time_scopes`).Scan(&revision, &completeRevision, &latestComplete); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if revision != 1 || completeRevision != 1 || latestComplete != 1 {
		t.Fatalf("complete snapshot state: %d/%d/%d", revision, completeRevision, latestComplete)
	}
	r, err = s.ImportTime(ctx, "repo", "human", "actor", nil, true)
	if err != nil || r.Revision != 1 {
		t.Fatalf("idempotent replay: %+v %v", r, err)
	}
	r, err = s.ImportTime(ctx, "repo", "human", "actor", nil, false)
	if err != nil || r.Revision != 1 {
		t.Fatalf("partial no-op: %+v %v", r, err)
	}
	read()
	if revision != 1 || completeRevision != 1 || latestComplete != 0 {
		t.Fatalf("partial must not erase last complete revision: %d/%d/%d", revision, completeRevision, latestComplete)
	}
	entry := timeInput("present", 100, 200)
	if _, err := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{entry}, true); err != nil {
		t.Fatal(err)
	}
	if r, err := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{entry}, false); err != nil || r.Revision != 2 {
		t.Fatalf("partial replay advanced the data revision: %+v %v", r, err)
	}
	if r, err := s.ImportTime(ctx, "repo", "human", "actor", nil, true); err != nil || r.Deleted != 1 {
		t.Fatalf("partial replay hid an authoritative deletion: %+v %v", r, err)
	}
}

func TestTimeImportRollbackOnQueueFailure(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	a := timeInput("record-a", 100, 200)
	if _, e := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{a}, true); e != nil {
		t.Fatal(e)
	}
	if _, e := s.db.Exec(`CREATE TRIGGER block_time_queue BEFORE INSERT ON time_ranges BEGIN SELECT RAISE(ABORT,'failure'); END`); e != nil {
		t.Fatal(e)
	}
	a.StartMS = 300
	a.EndMS = 400
	if _, e := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{a}, true); e == nil {
		t.Fatal("queue failure accepted")
	}
	var start, revision int64
	if e := s.db.QueryRow(`SELECT start_ms FROM time_entries`).Scan(&start); e != nil || start != 100 {
		t.Fatalf("entry changed: %d %v", start, e)
	}
	if e := s.db.QueryRow(`SELECT revision FROM time_scopes`).Scan(&revision); e != nil || revision != 1 {
		t.Fatalf("revision changed: %d %v", revision, e)
	}
}
func TestTimeImportMigrationFromV8(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	if e := s.Apply(ctx, batch(id)); e != nil {
		t.Fatal(e)
	}
	for _, table := range []string{"time_decision_history", "manual_decisions", "time_assignments", "time_candidates", "time_ranges", "time_entries", "time_scopes"} {
		if _, e := s.db.Exec("DROP TABLE " + table); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := s.db.Exec(`PRAGMA user_version=8`); e != nil {
		t.Fatal(e)
	}
	s.Close()
	old, e := OpenExisting(ctx, opts)
	if e != ErrUpgradeRequired {
		if old != nil {
			old.Close()
		}
		t.Fatalf("old schema read: %v", e)
	}
	upgraded, e := Open(ctx, opts)
	if e != nil {
		t.Fatal(e)
	}
	defer upgraded.Close()
	if timeCount(t, upgraded, "observations") != 1 || timeCount(t, upgraded, "usage_events") != 1 {
		t.Fatal("collector data lost")
	}
	for _, table := range []string{"time_scopes", "time_entries", "time_ranges", "time_candidates", "time_assignments", "manual_decisions", "time_decision_history"} {
		if timeCount(t, upgraded, table) != 0 {
			t.Fatalf("%s not created empty", table)
		}
	}
	var n sql.NullString
	if e := upgraded.db.QueryRow(`SELECT task_id FROM manual_decisions LIMIT 1`).Scan(&n); e != sql.ErrNoRows {
		t.Fatalf("manual table: %v", e)
	}
}

func TestTimeImportQueueResetsCursorAndLeavesCollectorUntouched(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	a := timeInput("record", 1000, 2000)
	if _, err := s.ImportTime(ctx, "dest", "human", "actor", []TimeEntryInput{a}, true); err != nil {
		t.Fatal(err)
	}
	queueID := s.ScopedID("time-range", "1000", "2000")
	if _, err := s.db.Exec(`UPDATE time_ranges SET cursor_ms=1500,cursor_id=? WHERE id=?`, s.ScopedID("observation", "old"), queueID); err != nil {
		t.Fatal(err)
	}
	a.StartMS, a.EndMS = 9000000000, 9000001000 // well outside any recent rolling window
	if _, err := s.ImportTime(ctx, "dest", "human", "actor", []TimeEntryInput{a}, true); err != nil {
		t.Fatal(err)
	}
	var cursor int64
	var cursorID string
	if err := s.db.QueryRow(`SELECT cursor_ms,cursor_id FROM time_ranges WHERE id=?`, queueID).Scan(&cursor, &cursorID); err != nil || cursor != 1000 || cursorID != "" {
		t.Fatalf("old range did not restart: %d %q %v", cursor, cursorID, err)
	}
	if timeCount(t, s, "observations") != 1 || timeCount(t, s, "usage_events") != 1 {
		t.Fatal("import mutated collector evidence")
	}
	if _, err := s.db.Exec(`INSERT INTO manual_decisions(obs_id,task_id,action,updated_ms) VALUES(?,?,?,?)`, s.ScopedID("observation", "absent"), s.ScopedID("time-task", "absent"), "reject", 1); err != nil {
		t.Fatalf("decision needs no live observation: %v", err)
	}
}

func TestTimeImportMigrationRollsBackOnLateDDLFailure(t *testing.T) {
	s, opts, _ := fixture(t)
	for _, table := range []string{"time_decision_history", "manual_decisions", "time_assignments", "time_candidates", "time_ranges", "time_entries", "time_scopes"} {
		if _, err := s.db.Exec("DROP TABLE " + table); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`CREATE TABLE idx_time_ranges_start (blocker INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA user_version=8`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if reopened, err := Open(context.Background(), opts); err == nil {
		reopened.Close()
		t.Fatal("broken migration accepted")
	}
	db, err := sql.Open("sqlite", "file:"+opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, n int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 8 {
		t.Fatalf("version not rolled back: %d %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='time_scopes'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("partial DDL retained: %d %v", n, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='time_decision_history'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("history DDL retained: %d %v", n, err)
	}
}
