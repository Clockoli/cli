//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"strings"
	"testing"
)

func TestSourceObservationComparisonIndexesSnapshotID(t *testing.T) {
	s, _, sourceID := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(sourceID)); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := snapshotSourceObservations(ctx, tx, sourceID); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT 1 FROM source_observations_before WHERE id=?`, batch(sourceID).Observations[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	indexed := false
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "SEARCH source_observations_before USING") && strings.Contains(detail, "INDEX") {
			indexed = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !indexed {
		t.Fatal("source observation comparison scans the unindexed snapshot for every live observation")
	}
}

func TestSourceInvalidationRangeUsesBothSidesOnce(t *testing.T) {
	s, id, _, _, _, _ := publicationFixture(t)
	ctx := context.Background()
	for _, force := range []bool{false, true} {
		// Imported interval [1000,2000). Move one native record across
		// each boundary, checking both old and new timestamps.
		for _, tc := range []struct {
			stamp int
			want  int
		}{{2000, 1}, {2001, 0}, {1000, 1}, {1500, 1}, {1500, 0}} {
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.Exec("DELETE FROM time_invalidations"); err != nil {
				t.Fatal(err)
			}
			if err = snapshotSourceObservations(ctx, tx, id); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec("UPDATE observations SET timestamp_ms=? WHERE source_id=?", tc.stamp, id); err != nil {
				t.Fatal(err)
			}
			if err = reconcileSourceObservations(ctx, tx, id, force); err != nil {
				t.Fatal(err)
			}
			var n int
			if err = tx.QueryRow("SELECT count(*) FROM time_invalidations").Scan(&n); err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if force && tc.stamp == 1500 {
				want = 1
			}
			if n != want {
				t.Fatalf("force=%t stamp=%d got %d invalidations, want %d", force, tc.stamp, n, want)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
}
