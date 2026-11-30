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

// The timestamp cutoff already implies membership in the recent-session set.
// Leave SQL unordered: the available (session_id, timestamp) index cannot
// satisfy timestamp ordering and otherwise requires a temporary sort.
func hermesMetadataQuery(since time.Time, hasMessageUID bool) (string, []any) {
	uidColumn := "NULL"
	if hasMessageUID {
		uidColumn = "message_uid"
	}
	cutoff := float64(since.Unix()) + float64(since.Nanosecond())/1e9
	return "SELECT id, session_id, role, timestamp, " + uidColumn + " FROM messages WHERE timestamp >= ? AND role IN ('user','assistant','tool')", []any{cutoff}
}

func readHermesMessages(ctx context.Context, path string, since time.Time) ([]LocalHermesMessage, error) {
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var hasMessageUID bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('messages') WHERE name = 'message_uid')").Scan(&hasMessageUID)
	if err != nil {
		return nil, err
	}
	query, args := hermesMetadataQuery(since, hasMessageUID)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type metadataRow struct {
		message   LocalHermesMessage
		id        int64
		timestamp float64
		uid       string
	}
	var pending []metadataRow
	for rows.Next() {
		var item metadataRow
		var uid sql.NullString
		if err := rows.Scan(&item.id, &item.message.SessionID, &item.message.Role, &item.timestamp, &uid); err != nil {
			return nil, err
		}
		if item.message.SessionID == "" || item.timestamp <= 0 || item.timestamp > 253402300799 || math.IsNaN(item.timestamp) || math.IsInf(item.timestamp, 0) {
			continue
		}
		item.uid = uid.String
		item.message.ID = strconv.FormatInt(item.id, 10)
		seconds, fraction := math.Modf(item.timestamp)
		item.message.Timestamp = time.Unix(int64(seconds), int64(fraction*1e9)).UTC()
		pending = append(pending, item)
	}
	readErr := rows.Err()
	// Compression copies must be deduplicated only after restoring the
	// former SQL ordering: earliest timestamp, then numeric message ID.
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].timestamp != pending[j].timestamp {
			return pending[i].timestamp < pending[j].timestamp
		}
		return pending[i].id < pending[j].id
	})
	out := make([]LocalHermesMessage, 0, len(pending))
	seenUID := make(map[string]bool)
	for _, item := range pending {
		if item.uid != "" {
			if seenUID[item.uid] {
				continue
			}
			seenUID[item.uid] = true
		}
		out = append(out, item.message)
	}
	return out, readErr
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
		// Keep a per-store bound and surface deadline errors with any rows read.
		// Full local histories can exceed the incremental SQLite parser budget.
		readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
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
