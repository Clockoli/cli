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
