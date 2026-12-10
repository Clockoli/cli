//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
)

// These transaction-local tables avoid loading unbounded native evidence into Go.
// A failed publication rolls back both the reconciliation and its queue writes.
func snapshotSourceObservations(ctx context.Context, tx *sql.Tx, sourceID string) error {
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE source_observations_before AS SELECT id,session_id,turn_id,kind,role,timestamp_ms FROM observations WHERE source_id=?`, sourceID); err != nil {
		return errors.New("activitystore: source evidence snapshot failed")
	}
	// The later NOT EXISTS comparison probes this snapshot by observation ID
	// once per live row. Without an index, a large source takes quadratic time.
	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX source_observations_before_id ON source_observations_before(id)`); err != nil {
		return errors.New("activitystore: source evidence snapshot index failed")
	}
	return nil
}

func reconcileSourceObservations(ctx context.Context, tx *sql.Tx, sourceID string, force bool) error {
	// Both directions matter: a disappeared ID and a newly arrived ID must
	// invalidate their respective historical time windows. Parent, kind, and
	// role are evidence changes even when the timestamp does not move.
	const changed = `WITH changed(stamp) AS (
  SELECT o.timestamp_ms FROM source_observations_before o WHERE NOT EXISTS
   (SELECT 1 FROM observations n WHERE n.source_id=? AND n.id=o.id AND n.session_id=o.session_id AND n.turn_id IS o.turn_id AND n.kind=o.kind AND n.role=o.role AND n.timestamp_ms=o.timestamp_ms)
  UNION
  SELECT n.timestamp_ms FROM observations n WHERE n.source_id=? AND NOT EXISTS
   (SELECT 1 FROM source_observations_before o WHERE o.id=n.id AND o.session_id=n.session_id AND o.turn_id IS n.turn_id AND o.kind=n.kind AND o.role=n.role AND o.timestamp_ms=n.timestamp_ms)
 ) `
	var difference int
	if err := tx.QueryRowContext(ctx, changed+`SELECT EXISTS(SELECT 1 FROM changed)`, sourceID, sourceID).Scan(&difference); err != nil {
		return errors.New("activitystore: source evidence comparison failed")
	}
	if difference != 0 {
		for _, table := range []string{"attribution_segments", "attribution_activities"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE source_id=?`, sourceID); err != nil {
				return errors.New("activitystore: source evidence invalidation failed")
			}
		}
	}
	if difference != 0 || force {
		stamps := changed
		if force {
			stamps = `WITH changed(stamp) AS (SELECT timestamp_ms FROM source_observations_before UNION SELECT timestamp_ms FROM observations WHERE source_id=?) `
			if _, err := tx.ExecContext(ctx, stamps+`INSERT INTO time_invalidations(scope_id,start_ms,end_ms) SELECT DISTINCT t.scope_id,t.start_ms,t.end_ms FROM time_entries t WHERE t.start_ms<t.end_ms AND EXISTS(SELECT 1 FROM changed c WHERE t.start_ms<=c.stamp AND t.end_ms>c.stamp)`, sourceID); err != nil {
				return errors.New("activitystore: source time invalidation failed")
			}
		} else if _, err := tx.ExecContext(ctx, stamps+`INSERT INTO time_invalidations(scope_id,start_ms,end_ms) SELECT DISTINCT t.scope_id,t.start_ms,t.end_ms FROM time_entries t WHERE t.start_ms<t.end_ms AND EXISTS(SELECT 1 FROM changed c WHERE t.start_ms<=c.stamp AND t.end_ms>c.stamp)`, sourceID, sourceID); err != nil {
			return errors.New("activitystore: source time invalidation failed")
		}
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE source_observations_before`); err != nil {
		return errors.New("activitystore: source evidence cleanup failed")
	}
	return nil
}
