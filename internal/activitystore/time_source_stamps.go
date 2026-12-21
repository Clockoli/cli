//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
)

// Deduplicate changed timestamps in the private transaction before bounded
// interval probes. A previously confirmed/assigned observation is already in
// source_time_stamps and cannot be skipped even if no time entry overlaps now.
func collectSourceTimeStamps(ctx context.Context, tx *sql.Tx) error {
	last := int64(-1)
	for {
		rows, err := tx.QueryContext(ctx, `SELECT timestamp_ms FROM source_time_changes WHERE timestamp_ms>? ORDER BY timestamp_ms LIMIT 256`, last)
		if err != nil {
			return err
		}
		stamps := make([]int64, 0, 256)
		for rows.Next() {
			var stamp int64
			if err = rows.Scan(&stamp); err != nil {
				break
			}
			stamps = append(stamps, stamp)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		if len(stamps) == 0 {
			return nil
		}
		for _, stamp := range stamps {
			var forced int
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM source_time_stamps WHERE timestamp_ms=?)`, stamp).Scan(&forced); err != nil {
				return err
			}
			if forced != 0 {
				continue
			}
			overlap, err := possiblyOverlappingTimeEntries(ctx, tx, stamp)
			if err != nil {
				return err
			}
			if overlap {
				if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO source_time_stamps(timestamp_ms) VALUES(?)`, stamp); err != nil {
					return err
				}
			}
		}
		last = stamps[len(stamps)-1]
	}
}
