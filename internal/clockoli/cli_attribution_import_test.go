package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"github.com/Clockoli/cli/internal/testfs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	_ "modernc.org/sqlite"
)

const syntheticTimeID = "01K3X7Q8N8F4J7R2JQZ5AKP1MD"
const syntheticTimeURL = "https://github.com/acme/foo/issues/123"

func timeExport(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "export")
	month := filepath.Join(dir, "times", "2026-08")
	if err := os.MkdirAll(month, 0700); err != nil {
		t.Fatal(err)
	}
	record := map[string]any{
		"schema_version": 1, "id": syntheticTimeID, "record_type": "work",
		"actor":       map[string]any{"kind": "human", "id": "github:123", "name": "tester"},
		"work_item":   map[string]any{"kind": "github_issue", "id": "url:" + syntheticTimeURL, "url": syntheticTimeURL, "title": "Private task title"},
		"activity":    map[string]any{"state": "completed", "started_at": "2026-08-26T08:15:00.000Z", "ended_at": "2026-08-26T09:42:00.000Z", "local_date": "2026-08-26", "timezone": "Europe/Berlin"},
		"producer":    map[string]any{"kind": "browser_extension", "name": "clockoli-chrome", "version": "0.2.0"},
		"description": "PRIVATE-CANARY", "metadata": map[string]any{}, "metrics": map[string]any{},
		"created_at": "2026-08-26T09:42:05.000Z", "updated_at": "2026-08-26T09:42:05.000Z",
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(month, "tester.jsonl"), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	indexDir := filepath.Join(dir, ".clockoli")
	if err := os.Mkdir(indexDir, 0700); err != nil {
		t.Fatal(err)
	}
	index, err := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{syntheticTimeURL: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{syntheticTimeID}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "tasks.json"), index, 0600); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func timeDBCounts(t *testing.T, db string) (int, int64, string) {
	t.Helper()
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var n int
	var rev int64
	var state string
	if err := conn.QueryRow("SELECT count(*) FROM time_entries").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow("SELECT revision,last_completeness FROM time_scopes").Scan(&rev, &state); err != nil {
		t.Fatal(err)
	}
	return n, rev, state
}

func TestAttributionTimeImportCLI(t *testing.T) {
	var help, helpErr bytes.Buffer
	if code := Run([]string{"help", "diagnostics"}, &help, &helpErr); code != 0 || !strings.Contains(help.String(), "attribution import --db ABSOLUTE_PATH") || !strings.Contains(help.String(), "--attest-unfiltered") {
		t.Fatalf("import help missing: %d %q %q", code, help.String(), helpErr.String())
	}
	dir := timeExport(t)
	if _, err := clockolitime.LoadDirectory(dir, "tester", clockolitime.Partial); err != nil {
		t.Fatalf("synthetic fixture invalid: %v", err)
	}
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	base := []string{"attribution", "import", "--db", db, "--directory", dir, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123"}
	invoke := func(args []string) (int, string, string) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(args, &out, &diag)
		if strings.Contains(out.String()+diag.String(), "PRIVATE-CANARY") || strings.Contains(out.String()+diag.String(), syntheticTimeID) || strings.Contains(out.String()+diag.String(), syntheticTimeURL) || strings.Contains(out.String()+diag.String(), dir) || strings.Contains(out.String()+diag.String(), db) {
			t.Fatal("private identity or path in CLI output")
		}
		return code, out.String(), diag.String()
	}
	// Complete is never authorized by its index/marker alone.
	if code, _, _ := invoke(append(append([]string{}, base...), "--complete")); code != 2 {
		t.Fatal("missing attestation accepted")
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("invalid invocation created db: %v", err)
	}
	if code, out, diag := invoke(base); code == 0 || !strings.Contains(out+diag, "uninitialized") {
		t.Fatalf("missing DB: %d %q %q", code, out, diag)
	}
	store, err := activitystore.Open(context.Background(), activitystore.Options{DBPath: db, ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, extra := range [][]string{{"--complete"}, {"--attest-unfiltered"}, {"--actor-id", "github:999"}, {"--destination", ""}, {"--directory", filepath.Join(dir, "absent")}} {
		args := append(append([]string{}, base...), extra...)
		if code, _, _ := invoke(args); code == 0 {
			t.Fatalf("invalid arguments accepted: %v", extra)
		}
	}
	if code, out, diag := invoke(base); code != 0 || !strings.Contains(out, `"records":1`) || !strings.Contains(out, `"state":"partial"`) {
		t.Fatalf("partial %d %q %q", code, out, diag)
	}
	if n, rev, state := timeDBCounts(t, db); n != 1 || rev != 1 || state != "partial" {
		t.Fatalf("partial state %d %d %s", n, rev, state)
	}
	if err := os.WriteFile(filepath.Join(dir, "times", "2026-08", "tester.jsonl"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, diag := invoke(base); code != 0 || !strings.Contains(out, `"records":0`) {
		t.Fatalf("empty partial %d %q %q", code, out, diag)
	}
	if n, rev, _ := timeDBCounts(t, db); n != 1 || rev != 1 {
		t.Fatalf("partial deleted: %d %d", n, rev)
	}
	if code, out, _ := invoke(append(append([]string{}, base...), "--complete", "--attest-unfiltered")); code == 0 || !strings.Contains(out, `"reason":"invalid_snapshot"`) {
		t.Fatalf("inconsistent index accepted: %d %q", code, out)
	}
	if n, rev, _ := timeDBCounts(t, db); n != 1 || rev != 1 {
		t.Fatalf("rejected complete mutated store: %d %d", n, rev)
	}
	if code, _, _ := invoke(append(append([]string{}, base...), "--complete")); code != 2 {
		t.Fatal("empty index alone authorized deletion")
	}
	index, err := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".clockoli", "tasks.json"), index, 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, diag := invoke(append(append([]string{}, base...), "--complete", "--attest-unfiltered")); code != 0 || !strings.Contains(out, `"state":"complete"`) {
		t.Fatalf("attested complete %d %q %q", code, out, diag)
	}
	if n, rev, state := timeDBCounts(t, db); n != 0 || rev != 2 || state != "complete" {
		t.Fatalf("complete deletion %d %d %s", n, rev, state)
	}
	if code, _, _ := invoke(append(append([]string{}, base...), "--complete", "--attest-unfiltered")); code != 0 {
		t.Fatal("replay failed")
	}
	if _, rev, _ := timeDBCounts(t, db); rev != 2 {
		t.Fatalf("replay changed revision: %d", rev)
	}
}

// Restore the genuine MVP v10 time-table shape, not just its user_version.
func syntheticMVPV10DB(t *testing.T) string {
	t.Helper()
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	s, err := activitystore.Open(context.Background(), activitystore.Options{DBPath: db, ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DROP TRIGGER IF EXISTS reconciliation_source_changed`, `DROP TRIGGER IF EXISTS reconciliation_observation_changed`, `DROP TRIGGER IF EXISTS reconciliation_observation_deleted`,
		`DROP TABLE IF EXISTS reconciliation_links`, `DROP TABLE IF EXISTS reconciliation_decisions`, `DROP TABLE IF EXISTS reconciliation_cursors`,
		`DROP TRIGGER IF EXISTS attribution_source_changed`, `DROP TRIGGER IF EXISTS attribution_activity_delete`, `DROP TRIGGER IF EXISTS attribution_task_delete`,
		`DROP TABLE IF EXISTS attribution_predictions`, `DROP TABLE IF EXISTS attribution_usage`, `DROP TABLE IF EXISTS attribution_segments`, `DROP TABLE IF EXISTS attribution_activity_fts`, `DROP TABLE IF EXISTS attribution_task_fts`, `DROP TABLE IF EXISTS attribution_activities`, `DROP TABLE IF EXISTS attribution_tasks`, `DROP TABLE IF EXISTS attribution_compaction_pending`,
		`DROP TABLE IF EXISTS time_invalidations`,
		`DROP TABLE attribution_overrides`,
		`CREATE TABLE mvp_scopes (id TEXT PRIMARY KEY,revision INTEGER NOT NULL DEFAULT 0,last_complete_revision INTEGER NOT NULL DEFAULT 0,last_import_complete INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO mvp_scopes SELECT id,revision,last_complete_revision,last_import_complete FROM time_scopes`,
		`CREATE TABLE mvp_entries (id TEXT PRIMARY KEY,scope_id TEXT NOT NULL REFERENCES time_scopes(id),task_id TEXT NOT NULL,repo_id TEXT NOT NULL,start_ms INTEGER NOT NULL,end_ms INTEGER NOT NULL CHECK(end_ms>=start_ms),source_revision TEXT NOT NULL,seen_revision INTEGER NOT NULL,issue_id TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO mvp_entries SELECT id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision,issue_id FROM time_entries`,
		`DROP TABLE time_entries`, `DROP TABLE time_scopes`, `ALTER TABLE mvp_scopes RENAME TO time_scopes`, `ALTER TABLE mvp_entries RENAME TO time_entries`,
		`CREATE INDEX idx_time_entries_scope ON time_entries(scope_id,seen_revision)`, `CREATE INDEX idx_time_entries_start ON time_entries(start_ms,id)`, `CREATE INDEX idx_time_entries_end ON time_entries(end_ms,start_ms,task_id)`, `CREATE INDEX idx_time_entries_task ON time_entries(task_id)`,
		`INSERT INTO time_scopes(id,revision,last_complete_revision,last_import_complete) VALUES('synthetic-mvp-scope',1,1,1)`,
		`INSERT INTO time_entries(id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision,issue_id) VALUES('synthetic-mvp-entry','synthetic-mvp-scope','synthetic-task','synthetic-repo',100,200,'synthetic-revision',1,'')`,
		`PRAGMA user_version=10`,
	} {
		if _, err := tx.Exec(q); err != nil {
			t.Fatalf("v10 fixture statement failed: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var version, columns int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 10 {
		t.Fatalf("v10 version %d: %v", version, err)
	}
	if err := conn.QueryRow(`SELECT count(*) FROM pragma_table_info('time_entries') WHERE name='task_kind_id'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("v10 time schema %d: %v", columns, err)
	}
	return db
}

func TestAttributionImportMigratesExistingMVPV10Safely(t *testing.T) {
	db := syntheticMVPV10DB(t)
	dir := timeExport(t)
	base := []string{"attribution", "import", "--db", db, "--directory", dir, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123"}
	invoke := func(args []string) (int, timeImportReport) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(args, &out, &diag)
		if strings.Contains(out.String()+diag.String(), "PRIVATE-CANARY") || strings.Contains(out.String()+diag.String(), syntheticTimeURL) || strings.Contains(out.String()+diag.String(), db) || strings.Contains(out.String()+diag.String(), dir) {
			t.Fatal("private data leaked")
		}
		var report timeImportReport
		if out.Len() > 0 && json.Unmarshal(out.Bytes(), &report) != nil {
			t.Fatalf("invalid report: %q", out.String())
		}
		return code, report
	}
	version := func() int {
		t.Helper()
		conn, err := sql.Open("sqlite", db)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var v int
		if err := conn.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if code, _ := invoke(append(append([]string{}, base...), "--complete")); code != 2 || version() != 10 {
		t.Fatal("invalid attestation migrated old database")
	}
	if code, report := invoke(append(append([]string{}, base...), "--actor-id", "github:999")); code == 0 || report.Reason != "actor_scope_mismatch" || version() != 10 {
		t.Fatalf("wrong actor migrated old database: %d %+v", code, report)
	}
	if err := testfs.Chmod(db, 0644); err != nil {
		t.Fatal(err)
	}
	if code, report := invoke(base); code == 0 || report.State != "unavailable" || version() != 10 {
		t.Fatalf("unsafe database migrated: %d %+v", code, report)
	}
	if err := testfs.Chmod(db, 0600); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(filepath.Dir(db), "identity.key")
	originalKey, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, bytes.Repeat([]byte{0x42}, len(originalKey)), 0600); err != nil {
		t.Fatal(err)
	}
	if code, report := invoke(base); code == 0 || report.State != "unavailable" || version() != 10 {
		t.Fatalf("mismatched key migrated: %d %+v", code, report)
	}
	if err := os.WriteFile(keyPath, originalKey, 0600); err != nil {
		t.Fatal(err)
	}
	if code, report := invoke(base); code != 0 || report.State != "partial" || report.Records != 1 {
		t.Fatalf("v10 import: %d %+v", code, report)
	}
	if version() <= 10 {
		t.Fatalf("import did not upgrade v10 database: %d", version())
	}
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var count, oldRevision, importedRevision int
	var state string
	if err := conn.QueryRow(`SELECT count(*) FROM time_entries`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("migrated row count: %d %v", count, err)
	}
	if err := conn.QueryRow(`SELECT revision FROM time_scopes WHERE id='synthetic-mvp-scope'`).Scan(&oldRevision); err != nil || oldRevision != 1 {
		t.Fatalf("existing MVP scope lost: %d %v", oldRevision, err)
	}
	if err := conn.QueryRow(`SELECT count(*) FROM time_entries WHERE id='synthetic-mvp-entry' AND start_ms=100 AND end_ms=200`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("existing MVP entry lost: %d %v", count, err)
	}
	if err := conn.QueryRow(`SELECT revision,last_completeness FROM time_scopes WHERE id!='synthetic-mvp-scope'`).Scan(&importedRevision, &state); err != nil || importedRevision != 1 || state != "partial" {
		t.Fatalf("migrated import revision: %d %s %v", importedRevision, state, err)
	}
}
