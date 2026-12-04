//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

// Rebuild the two time tables in their actual MVP v10 shape, rather than
// lowering user_version on a v13 database with its newer columns intact.
func TestGenuineMVPV10TimeEvidenceUpgrade(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	in := timeInput("mvp-record", 100, 200)
	if _, err := s.ImportTime(ctx, "destination", "user", "actor", []TimeEntryInput{in}, true); err != nil {
		t.Fatal(err)
	}
	scope := s.ScopedID("time-scope", "destination", "user", "actor")
	var before int64
	if err := s.db.QueryRow(`SELECT revision FROM time_scopes WHERE id=?`, scope).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	defer s.db.Exec(`PRAGMA foreign_keys=ON`)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DROP TRIGGER IF EXISTS reconciliation_source_changed`, `DROP TRIGGER IF EXISTS reconciliation_observation_changed`, `DROP TRIGGER IF EXISTS reconciliation_observation_deleted`,
		`DROP TABLE IF EXISTS reconciliation_links`, `DROP TABLE IF EXISTS reconciliation_decisions`, `DROP TABLE IF EXISTS reconciliation_cursors`,
		`DROP TRIGGER IF EXISTS attribution_source_changed`, `DROP TRIGGER IF EXISTS attribution_activity_delete`, `DROP TRIGGER IF EXISTS attribution_task_delete`,
		`DROP TABLE IF EXISTS attribution_predictions`, `DROP TABLE IF EXISTS attribution_overrides`, `DROP TABLE IF EXISTS attribution_usage`, `DROP TABLE IF EXISTS attribution_segments`, `DROP TABLE IF EXISTS attribution_activity_fts`, `DROP TABLE IF EXISTS attribution_task_fts`, `DROP TABLE IF EXISTS attribution_activities`, `DROP TABLE IF EXISTS attribution_tasks`, `DROP TABLE IF EXISTS attribution_compaction_pending`,
		`DROP TABLE IF EXISTS time_invalidations`,
		`CREATE TABLE mvp_scopes (id TEXT PRIMARY KEY,revision INTEGER NOT NULL DEFAULT 0,last_complete_revision INTEGER NOT NULL DEFAULT 0,last_import_complete INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO mvp_scopes SELECT id,revision,last_complete_revision,last_import_complete FROM time_scopes`,
		`CREATE TABLE mvp_entries (id TEXT PRIMARY KEY,scope_id TEXT NOT NULL REFERENCES time_scopes(id),task_id TEXT NOT NULL,repo_id TEXT NOT NULL,start_ms INTEGER NOT NULL,end_ms INTEGER NOT NULL CHECK(end_ms>=start_ms),source_revision TEXT NOT NULL,seen_revision INTEGER NOT NULL,issue_id TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO mvp_entries SELECT id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision,issue_id FROM time_entries`,
		`DROP TABLE time_entries`, `DROP TABLE time_scopes`,
		`ALTER TABLE mvp_scopes RENAME TO time_scopes`, `ALTER TABLE mvp_entries RENAME TO time_entries`,
		`CREATE INDEX idx_time_entries_scope ON time_entries(scope_id,seen_revision)`, `CREATE INDEX idx_time_entries_start ON time_entries(start_ms,id)`, `CREATE INDEX idx_time_entries_end ON time_entries(end_ms,start_ms,task_id)`, `CREATE INDEX idx_time_entries_task ON time_entries(task_id)`,
		`PRAGMA user_version=10`,
	} {
		if _, err := tx.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version, revision, count int64
	if err := reopened.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("schema %d: %v", version, err)
	}
	if err := reopened.db.QueryRow(`SELECT revision FROM time_scopes WHERE id=?`, scope).Scan(&revision); err != nil || revision != before {
		t.Fatalf("MVP revision %d: %v", revision, err)
	}
	if err := reopened.db.QueryRow(`SELECT count(*) FROM time_entries WHERE scope_id=?`, scope).Scan(&count); err != nil || count != 1 {
		t.Fatalf("MVP row count %d: %v", count, err)
	}
	var projection string
	if err := reopened.db.QueryRow(`SELECT projection FROM time_scopes WHERE id=?`, scope).Scan(&projection); err != nil || projection != "mvp" {
		t.Fatalf("migrated MVP provenance %q: %v", projection, err)
	}
	beforeReport, err := reopened.TimeReport(ctx, 100, 400)
	if err != nil || beforeReport.HumanTimeMS != 100 || beforeReport.ScopeCount != 1 {
		t.Fatalf("migrated MVP report %+v: %v", beforeReport, err)
	}
	if got, ok, err := reopened.Cursor(ctx, id); err != nil || !ok || got.Generation != 1 {
		t.Fatalf("MVP cursor %+v %v %v", got, ok, err)
	}
	if got, err := reopened.ImportTime(ctx, "destination", "user", "actor", []TimeEntryInput{in}, true); err != nil || got.Revision != before || got.Added+got.Changed+got.Deleted != 0 {
		t.Fatalf("MVP replay %+v: %v", got, err)
	}
	if err := reopened.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, importRecord("01ARZ3NDEKTSV4RRFFQ69G5FAV", "https://github.com/a/b/issues/1", 300, 400))); err != nil {
		t.Fatalf("Phase import: %v", err)
	}
	if err := reopened.db.QueryRow(`SELECT count(*) FROM time_entries`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("both importers: %d %v", count, err)
	}
	afterReport, err := reopened.TimeReport(ctx, 100, 400)
	if err != nil || afterReport.HumanTimeMS != beforeReport.HumanTimeMS || afterReport.ScopeCount != 1 {
		t.Fatalf("MVP report changed after Phase import %+v: %v", afterReport, err)
	}
}
