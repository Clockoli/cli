//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strconv"
)

// sourceTimeSnapshot keeps only the source's published evidence in SQL. A
// replacement compares old and new keyed observations, not unrelated history.
func sourceTimeSnapshot(ctx context.Context, tx *sql.Tx, source string, replace bool, incoming []Observation) error {
	for _, q := range []string{
		`CREATE TEMP TABLE source_time_before(id TEXT PRIMARY KEY,timestamp_ms INTEGER NOT NULL,session_id TEXT NOT NULL)`,
		`CREATE TEMP TABLE source_time_after(id TEXT PRIMARY KEY,timestamp_ms INTEGER NOT NULL,session_id TEXT NOT NULL)`,
		`CREATE TEMP TABLE source_time_stamps(timestamp_ms INTEGER PRIMARY KEY)`,
		`CREATE TEMP TABLE source_time_changes(timestamp_ms INTEGER PRIMARY KEY)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if replace {
		_, err := tx.ExecContext(ctx, `INSERT INTO source_time_before SELECT id,timestamp_ms,session_id FROM observations WHERE source_id=?`, source)
		return err
	}
	// Incoming batches are bounded pages. Do not scan the full published source
	// on append-only writes; the primary key probes only touched observations.
	for _, v := range incoming {
		if _, err := tx.ExecContext(ctx, `INSERT INTO source_time_before SELECT id,timestamp_ms,session_id FROM observations WHERE id=? AND source_id=?`, v.ID, source); err != nil {
			return err
		}
	}
	return nil
}

func reconcileSourceTime(ctx context.Context, tx *sql.Tx, s *Store, source string, replace bool, incoming []Observation) error {
	if replace {
		if _, err := tx.ExecContext(ctx, `INSERT INTO source_time_after SELECT id,timestamp_ms,session_id FROM observations WHERE source_id=?`, source); err != nil {
			return err
		}
	} else {
		for _, v := range incoming {
			if _, err := tx.ExecContext(ctx, `INSERT INTO source_time_after SELECT id,timestamp_ms,session_id FROM observations WHERE id=? AND source_id=?`, v.ID, source); err != nil {
				return err
			}
		}
	}
	// Old and new timestamps both need retrospective reconciliation. An absent
	// observation loses its derived evidence, while its manual decision survives.
	// Source collection can predate the first Clockoli import by years. Do
	// not enqueue one range per historical message when no task interval can
	// match; a later time import enqueues its interval against stored evidence.
	var hasEntries int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM time_entries t JOIN time_scopes s ON s.id=t.scope_id AND s.projection='mvp' LIMIT 1)`).Scan(&hasEntries); err != nil {
		return err
	}
	if hasEntries != 0 {
		// Replacement can retain every keyed ID and timestamp while making
		// previously matched source context stale at the new generation.
		if replace {
			if err := invalidateStaleSourceTimeContext(ctx, tx, s, source); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`INSERT OR IGNORE INTO source_time_changes SELECT b.timestamp_ms FROM source_time_before b LEFT JOIN source_time_after a ON a.id=b.id WHERE a.id IS NULL OR a.timestamp_ms!=b.timestamp_ms OR a.session_id!=b.session_id`,
			`INSERT OR IGNORE INTO source_time_changes SELECT a.timestamp_ms FROM source_time_after a LEFT JOIN source_time_before b ON b.id=a.id WHERE b.id IS NULL OR a.timestamp_ms!=b.timestamp_ms OR a.session_id!=b.session_id`,
			`INSERT OR IGNORE INTO source_time_stamps SELECT b.timestamp_ms FROM source_time_before b LEFT JOIN source_time_after a ON a.id=b.id WHERE (a.id IS NULL OR a.timestamp_ms!=b.timestamp_ms OR a.session_id!=b.session_id) AND EXISTS(SELECT 1 FROM manual_decisions m WHERE m.obs_id=b.id AND m.action='confirm')`,
			`INSERT OR IGNORE INTO source_time_stamps SELECT a.timestamp_ms FROM source_time_after a LEFT JOIN source_time_before b ON b.id=a.id WHERE (b.id IS NULL OR a.timestamp_ms!=b.timestamp_ms OR a.session_id!=b.session_id) AND (EXISTS(SELECT 1 FROM manual_decisions m WHERE m.obs_id=a.id AND m.action='confirm') OR EXISTS(SELECT 1 FROM time_assignments old WHERE old.obs_id=a.id))`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		if err := collectSourceTimeStamps(ctx, tx); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`DELETE FROM time_candidates WHERE obs_id IN (SELECT b.id FROM source_time_before b LEFT JOIN source_time_after a ON a.id=b.id WHERE a.id IS NULL OR a.timestamp_ms!=b.timestamp_ms OR a.session_id!=b.session_id)`,
		`DELETE FROM time_assignments WHERE obs_id IN (SELECT b.id FROM source_time_before b LEFT JOIN source_time_after a ON a.id=b.id WHERE a.id IS NULL OR a.timestamp_ms!=b.timestamp_ms OR a.session_id!=b.session_id)`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	last := int64(-1)
	for {
		rows, err := tx.QueryContext(ctx, `SELECT timestamp_ms FROM source_time_stamps WHERE timestamp_ms>? ORDER BY timestamp_ms LIMIT 256`, last)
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
			break
		}
		for _, stamp := range stamps {
			if stamp == math.MaxInt64 {
				return errors.New("activitystore: time interval exhausted")
			}
			end := stamp + 1
			id := s.ScopedID("time-range", strconv.FormatInt(stamp, 10), strconv.FormatInt(end, 10))
			if _, err = tx.ExecContext(ctx, `INSERT INTO time_ranges(id,start_ms,end_ms,cursor_ms,cursor_id) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET cursor_ms=excluded.cursor_ms,cursor_id=excluded.cursor_id`, id, stamp, end, stamp, ""); err != nil {
				return err
			}
		}
		last = stamps[len(stamps)-1]
	}
	for _, q := range []string{`DROP TABLE source_time_changes`, `DROP TABLE source_time_stamps`, `DROP TABLE source_time_after`, `DROP TABLE source_time_before`} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

func invalidateStaleSourceTimeContext(ctx context.Context, tx *sql.Tx, s *Store, source string) error {
	rows, err := tx.QueryContext(ctx, `SELECT e.anchor_ms FROM time_source_evidence e JOIN sources current ON current.source_id=e.source_id WHERE e.source_id=? AND e.generation<>current.generation`, source)
	if err != nil {
		return err
	}
	var anchors []int64
	for rows.Next() {
		var anchor int64
		if err = rows.Scan(&anchor); err != nil {
			break
		}
		anchors = append(anchors, anchor)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	for _, anchor := range anchors {
		if anchor > math.MaxInt64-sourceEvidenceHorizonMS {
			return errors.New("activitystore: invalid source evidence horizon")
		}
		end := anchor + sourceEvidenceHorizonMS
		var first, last sql.NullInt64
		if err = tx.QueryRowContext(ctx, `SELECT min(timestamp_ms),max(timestamp_ms) FROM observations WHERE source_id=? AND timestamp_ms>=? AND timestamp_ms<?`, source, anchor, end).Scan(&first, &last); err != nil {
			return err
		}
		if !first.Valid {
			continue
		}
		// Hide stale derived confidence while the bounded historical range
		// is pending. Keep manual decisions in their independent history.
		for _, q := range []string{
			`DELETE FROM time_candidates WHERE obs_id IN (SELECT id FROM observations WHERE source_id=? AND timestamp_ms>=? AND timestamp_ms<?)`,
			`DELETE FROM time_assignments WHERE obs_id IN (SELECT id FROM observations WHERE source_id=? AND timestamp_ms>=? AND timestamp_ms<?)`,
		} {
			if _, err = tx.ExecContext(ctx, q, source, anchor, end); err != nil {
				return err
			}
		}
		if last.Int64 == math.MaxInt64 {
			return errors.New("activitystore: time interval exhausted")
		}
		stop := last.Int64 + 1
		id := s.ScopedID("time-range", strconv.FormatInt(first.Int64, 10), strconv.FormatInt(stop, 10))
		if _, err = tx.ExecContext(ctx, `INSERT INTO time_ranges(id,start_ms,end_ms,cursor_ms,cursor_id) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET cursor_ms=excluded.cursor_ms,cursor_id=excluded.cursor_id`, id, first.Int64, stop, first.Int64, ""); err != nil {
			return err
		}
	}
	return nil
}
