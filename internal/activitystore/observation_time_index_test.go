//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// v7 differs from v8 only by the observation time index. Remove the index,
// rather than merely lowering user_version, to exercise a genuine v7 schema.
func downgradeObservationsToV7(t *testing.T, s *Store) {
	t.Helper()
	for _, table := range []string{"attribution_activity_fts", "attribution_activities", "attribution_task_fts", "attribution_segments", "attribution_usage", "attribution_predictions", "attribution_overrides", "attribution_tasks"} {
		if _, err := s.db.Exec(`DROP TABLE ` + table); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`DROP INDEX IF EXISTS idx_observations_time`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA user_version=7`); err != nil {
		t.Fatal(err)
	}
}

func TestV8ObservationTimeIndexMigratesV7Evidence(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	original := batch(id)
	original.Observations = append(original.Observations, Observation{ID: strings.Repeat("3", 64), SessionID: original.Sessions[0].ID, TurnID: original.Turns[0].ID, Kind: "message", TimestampMS: 101})
	original.Observations = append(original.Observations, Observation{ID: strings.Repeat("4", 64), SessionID: original.Sessions[0].ID, TurnID: original.Turns[0].ID, Kind: "message", TimestampMS: 200})
	if err := s.Apply(ctx, original); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Observations[0].ID = strings.Repeat("1", 64)
	next.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	downgradeObservationsToV7(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if old, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		if old != nil {
			old.Close()
		}
		t.Fatalf("v7 accepted: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version int
	if err := reopened.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("version %d: %v", version, err)
	}
	if cursor, ok, err := reopened.Cursor(ctx, id); err != nil || !ok || cursor != base {
		t.Fatalf("cursor changed: %+v %v", cursor, err)
	}
	if got, ok, err := reopened.Stage(ctx, id); err != nil || !ok || got != stage {
		t.Fatalf("stage changed: %+v %v", got, err)
	}
	if got := counts(t, reopened); got[3] != 3 || got[4] != 1 {
		t.Fatalf("live evidence changed: %v", got)
	}
	for _, tc := range []struct{ table, id string }{{"stage_observations", next.Observations[0].ID}, {"stage_usage", next.Usage[0].ID}} {
		var n int
		if err := reopened.db.QueryRow(`SELECT count(*) FROM `+tc.table+` WHERE id=?`, tc.id).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s evidence: %d %v", tc.table, n, err)
		}
	}
	var output int64
	if err := reopened.db.QueryRow(`SELECT output_tokens FROM usage_events WHERE id=?`, original.Usage[0].ID).Scan(&output); err != nil || output != 5 {
		t.Fatalf("usage counters: %d %v", output, err)
	}
	rows, err := reopened.db.Query(`EXPLAIN QUERY PLAN SELECT id FROM observations WHERE timestamp_ms>=? AND timestamp_ms<? ORDER BY timestamp_ms,id`, int64(101), int64(201))
	if err != nil {
		t.Fatal(err)
	}
	var plan strings.Builder
	for rows.Next() {
		var a, b, c int
		var detail string
		if err := rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if !strings.Contains(plan.String(), "idx_observations_time") || strings.Contains(plan.String(), "USE TEMP B-TREE") {
		t.Fatalf("range query not index ordered: %s", plan.String())
	}
	for _, tc := range []struct {
		lower, upper int64
		want         []string
	}{
		{101, 102, []string{strings.Repeat("3", 64), strings.Repeat("d", 64)}},
		{102, 200, nil},
		{200, 201, []string{strings.Repeat("4", 64)}},
		{201, 300, nil},
	} {
		rows, err := reopened.db.Query(`SELECT id FROM observations WHERE timestamp_ms>=? AND timestamp_ms<? ORDER BY timestamp_ms,id`, tc.lower, tc.upper)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			got = append(got, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("range [%d,%d): %v want %v", tc.lower, tc.upper, got, tc.want)
		}
	}
}

func TestV8ObservationTimeIndexFailureRollsBack(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	original := batch(id)
	if err := s.Apply(ctx, original); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Observations[0].ID = strings.Repeat("1", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	downgradeObservationsToV7(t, s)
	if _, err := s.db.Exec(`CREATE TABLE idx_observations_time (blocker INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if opened, err := Open(ctx, opts); err == nil {
		opened.Close()
		t.Fatal("migration accepted index name blocker")
	}
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, n int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 7 {
		t.Fatalf("rollback version: %d %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='idx_observations_time'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("partial index: %d %v", n, err)
	}
	for _, tc := range []struct{ table, id string }{{"observations", original.Observations[0].ID}, {"usage_events", original.Usage[0].ID}, {"stage_observations", next.Observations[0].ID}} {
		if err := db.QueryRow(`SELECT count(*) FROM `+tc.table+` WHERE id=?`, tc.id).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s changed: %d %v", tc.table, n, err)
		}
	}
	// A failure after the DDL also rolls back both the index and version.
	if _, err := db.Exec(`DROP TABLE idx_observations_time`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE key_verifier SET verifier=? WHERE id=1`, strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	if opened, err := Open(ctx, opts); err == nil {
		opened.Close()
		t.Fatal("corrupt verifier accepted")
	}
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 7 {
		t.Fatalf("post-DDL rollback version: %d %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='idx_observations_time'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("post-DDL rollback index: %d %v", n, err)
	}
	if _, err := db.Exec(`UPDATE key_verifier SET verifier=? WHERE id=1`, s.ScopedID("activitystore-key-verifier")); err != nil {
		t.Fatal(err)
	}
	migrated, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	if got, ok, err := migrated.Stage(ctx, id); err != nil || !ok || got.SourceID != id {
		t.Fatalf("recovered stage: %+v %v", got, err)
	}
}
