//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"sort"
)

const maxTimeEntryScanRows = 4096

// One of the two indexed bounds must be complete. The future side is usually
// short for recent activity after a large historical import; the past side
// still handles older observations whose future side exceeds the scan budget.
// Neither query performs
// DISTINCT/ORDER BY over the entire set before the LIMIT.
func boundedTimeEntrySide(ctx context.Context, tx *sql.Tx, stamp int64, future bool) ([]string, bool, error) {
	query := `SELECT t.task_id,t.start_ms,t.end_ms FROM time_entries t INDEXED BY idx_time_entries_start JOIN time_scopes s ON s.id=t.scope_id AND s.projection='mvp' WHERE t.start_ms<=? ORDER BY t.start_ms,t.id LIMIT 4097`
	if future {
		query = `SELECT t.task_id,t.start_ms,t.end_ms FROM time_entries t INDEXED BY idx_time_entries_end JOIN time_scopes s ON s.id=t.scope_id AND s.projection='mvp' WHERE t.end_ms>? ORDER BY t.end_ms,t.start_ms,t.task_id LIMIT 4097`
	}
	rows, err := tx.QueryContext(ctx, query, stamp)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	tasks := make([]string, 0)
	for scanned := 0; rows.Next(); scanned++ {
		if scanned == maxTimeEntryScanRows {
			return nil, false, nil
		}
		var task string
		var start, end int64
		if err = rows.Scan(&task, &start, &end); err != nil {
			return nil, false, err
		}
		if start <= stamp && end > stamp {
			tasks = append(tasks, task)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, false, err
	}
	return tasks, true, nil
}

// A dense history is not evidence of no overlap. Publication queues it
// conservatively; matching later reports the bounded-work failure explicitly.
func possiblyOverlappingTimeEntries(ctx context.Context, tx *sql.Tx, stamp int64) (bool, error) {
	entries, complete, err := boundedTimeEntrySide(ctx, tx, stamp, true)
	if err != nil {
		return false, err
	}
	if !complete {
		entries, complete, err = boundedTimeEntrySide(ctx, tx, stamp, false)
		if err != nil {
			return false, err
		}
	}
	return !complete || len(entries) > 0, nil
}

func boundedOverlappingTasks(ctx context.Context, tx *sql.Tx, observationID string, stamp int64) ([]string, error) {
	entries, complete, err := boundedTimeEntrySide(ctx, tx, stamp, true)
	if err != nil {
		return nil, err
	}
	if !complete {
		entries, complete, err = boundedTimeEntrySide(ctx, tx, stamp, false)
		if err != nil {
			return nil, err
		}
		if !complete {
			return nil, errors.New("activitystore: time entry scan budget exceeded")
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT task_id FROM manual_decisions WHERE obs_id=? AND action='reject' LIMIT 4097`, observationID)
	if err != nil {
		return nil, err
	}
	rejected := make(map[string]bool)
	for rows.Next() {
		var task string
		if err = rows.Scan(&task); err != nil {
			break
		}
		rejected[task] = true
		if len(rejected) > maxTimeEntryScanRows {
			err = errors.New("activitystore: time decision scan budget exceeded")
			break
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	unique := make(map[string]bool)
	for _, task := range entries {
		if rejected[task] {
			continue
		}
		unique[task] = true
		if len(unique) > maxOverlappingTasks {
			return nil, errors.New("activitystore: too many overlapping tasks")
		}
	}
	tasks := make([]string, 0, len(unique))
	for task := range unique {
		tasks = append(tasks, task)
	}
	sort.Strings(tasks)
	return tasks, nil
}
