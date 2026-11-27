//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"os"
	"sort"
	"strconv"
	"time"
)

// LocalHermesMessage is an observed message timestamp, not a turn boundary.
// The SQL projection never reads message content, reasoning or tool arguments.
type LocalHermesMessage struct {
	ID        string
	SessionID string
	Role      string
	Timestamp time.Time
}

func readHermesMessages(ctx context.Context, path string, since time.Time) ([]LocalHermesMessage, error) {
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	cutoff := float64(since.Unix()) + float64(since.Nanosecond())/1e9
	var hasMessageUID bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('messages') WHERE name = 'message_uid')").Scan(&hasMessageUID)
	if err != nil {
		return nil, err
	}
	uidColumn := "NULL"
	if hasMessageUID {
		uidColumn = "message_uid"
	}
	query := "SELECT id, session_id, role, timestamp, " + uidColumn + " FROM messages WHERE timestamp >= ? AND role IN ('user','assistant','tool')"
	args := []any{cutoff}
	if !since.IsZero() {
		query += " AND " + hermesRecentSessionPredicate
		args = append(args, cutoff)
	}
	query += " ORDER BY timestamp, id"
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LocalHermesMessage, 0)
	seenUID := make(map[string]bool)
	for rows.Next() {
		var row LocalHermesMessage
		var id int64
		var timestamp float64
		var uid sql.NullString
		if err := rows.Scan(&id, &row.SessionID, &row.Role, &timestamp, &uid); err != nil {
			return out, err
		}
		if row.SessionID == "" || timestamp <= 0 || timestamp > 253402300799 || math.IsNaN(timestamp) || math.IsInf(timestamp, 0) {
			continue
		}
		if uid.Valid && uid.String != "" {
			if seenUID[uid.String] {
				continue
			}
			seenUID[uid.String] = true
		}
		row.ID = strconv.FormatInt(id, 10)
		seconds, fraction := math.Modf(timestamp)
		row.Timestamp = time.Unix(int64(seconds), int64(fraction*1e9)).UTC()
		out = append(out, row)
	}
	return out, rows.Err()
}

// LocalHermesMessages uses the upstream Hermes discovery and read-only SQLite
// driver. Committed WAL data is visible without copying or modifying the DB.
func LocalHermesMessages(ctx context.Context, since time.Time) ([]LocalHermesMessage, error) {
	paths, err := hermesStorePaths(ctx)
	if err != nil {
		return nil, err
	}
	var out []LocalHermesMessage
	var scanErr error
	seen := make(map[[3]string]bool)
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			continue
		} else if err != nil {
			scanErr = errors.Join(scanErr, err)
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		rows, err := readHermesMessages(readCtx, path, since)
		cancel()
		scanErr = errors.Join(scanErr, err)
		for _, row := range rows {
			key := [3]string{row.SessionID, row.ID, row.Timestamp.Format(time.RFC3339Nano)}
			if !seen[key] {
				seen[key] = true
				out = append(out, row)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Timestamp.Equal(out[j].Timestamp) {
			return out[i].Timestamp.Before(out[j].Timestamp)
		}
		if out[i].SessionID != out[j].SessionID {
			return out[i].SessionID < out[j].SessionID
		}
		return out[i].ID < out[j].ID
	})
	return out, scanErr
}
