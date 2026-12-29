//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"time"
)

// ReadLocalHermesSessionDateRange completes both indexed session passes in a
// single pinned WAL transaction. A budget stop returns no publishable rows.
func ReadLocalHermesSessionDateRange(ctx context.Context, path string, start, end time.Time) (messages []LocalHermesDateMessage, sessions []LocalHermesSessionRow, complete bool, readErr error) {
	defer func() {
		if readErr != nil {
			messages, sessions, complete = nil, nil, false
			if !errors.Is(readErr, context.Canceled) && !errors.Is(readErr, context.DeadlineExceeded) && !errors.Is(readErr, ErrLocalHermesInvalidMetadata) && !errors.Is(readErr, ErrLocalHermesSnapshotChanged) {
				readErr = errors.New("Hermes date range read failed")
			}
		}
	}()
	if start.IsZero() || !start.Before(end) {
		return nil, nil, false, localHermesInvalid("invalid date window")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false, err
	}
	defer f.Close()
	initial, err := f.Stat()
	if err != nil {
		return nil, nil, false, err
	}
	if !initial.Mode().IsRegular() {
		return nil, nil, false, localHermesInvalid("Hermes main file is not regular")
	}
	identity, err := clockoliJSONLFileID(f, initial)
	if err != nil {
		return nil, nil, false, err
	}
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return nil, nil, false, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	defer conn.Close()
	check := func() error {
		return conn.Raw(func(raw any) error { return openCodeSQLiteOpenedMainFileMatches(raw, identity) })
	}
	if err = check(); err != nil {
		return nil, nil, false, err
	}
	if _, err = conn.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return nil, nil, false, err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, false, err
	}
	defer tx.Rollback()
	msgCols, err := localHermesColumns(ctx, tx, "messages")
	if err != nil {
		return nil, nil, false, err
	}
	sessionCols, err := localHermesColumns(ctx, tx, "sessions")
	if err != nil {
		return nil, nil, false, err
	}
	msgIndex, err := localHermesDateIndex(ctx, tx, "session_id", "timestamp")
	if err != nil {
		return nil, nil, false, err
	}
	activeIndex, err := localHermesEffectiveActivityIndex(ctx, tx)
	if err != nil {
		return nil, nil, false, err
	}
	lower := float64(start.Unix()) + float64(start.Nanosecond())/1e9
	upper := float64(end.Unix()) + float64(end.Nanosecond())/1e9
	const maxSessions, maxMessages, maxBytes = 4096, 8192, 8 * 1024 * 1024
	usedBytes, scanned := 0, 0
	for pass := 0; pass < 2; pass++ {
		var lastID string
		var lastActivity float64
		for {
			var sid sql.NullString
			var activity sql.NullFloat64
			if pass == 0 {
				err = tx.QueryRowContext(ctx, "SELECT "+localHermesBoundedText("id")+",COALESCE(last_activity_at,started_at) FROM sessions INDEXED BY "+activeIndex+" WHERE COALESCE(last_activity_at,started_at)>=? AND (COALESCE(last_activity_at,started_at)>? OR (COALESCE(last_activity_at,started_at)=? AND id>?)) ORDER BY COALESCE(last_activity_at,started_at),id LIMIT 1", lower, lastActivity, lastActivity, lastID).Scan(&sid, &activity)
			} else {
				err = tx.QueryRowContext(ctx, "SELECT "+localHermesBoundedText("id")+" FROM sessions WHERE id>? ORDER BY id LIMIT 1", lastID).Scan(&sid)
			}
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return nil, nil, false, err
			}
			if !sid.Valid || sid.String == "" {
				return nil, nil, false, localHermesInvalid("invalid session identity")
			}
			lastID = sid.String
			if pass == 0 {
				lastActivity = activity.Float64
			}
			scanned++
			if scanned > maxSessions {
				return nil, nil, false, nil
			}
			if pass == 1 {
				var effective sql.NullFloat64
				if err = tx.QueryRowContext(ctx, "SELECT COALESCE(last_activity_at,started_at) FROM sessions WHERE id=?", sid.String).Scan(&effective); err != nil {
					return nil, nil, false, err
				}
				if effective.Valid && effective.Float64 >= lower {
					continue
				}
			}
			rows, e := tx.QueryContext(ctx, "SELECT id,timestamp FROM messages INDEXED BY "+msgIndex+" WHERE session_id=? AND timestamp>=? AND timestamp<? ORDER BY timestamp,id LIMIT 8193", sid.String, lower, upper)
			if e != nil {
				return nil, nil, false, e
			}
			type key struct {
				id    int64
				stamp float64
			}
			keys := make([]key, 0, 8193)
			for rows.Next() {
				var k key
				if e = rows.Scan(&k.id, &k.stamp); e != nil {
					break
				}
				if k.id <= 0 {
					e = localHermesInvalid("invalid message identity")
					break
				}
				keys = append(keys, k)
			}
			if e == nil {
				e = rows.Err()
			}
			_ = rows.Close()
			if e != nil {
				return nil, nil, false, e
			}
			if len(keys) > maxMessages || len(messages)+len(keys) > maxMessages {
				return nil, nil, false, nil
			}
			if len(keys) == 0 {
				// Session boundaries and cumulative usage are date evidence even
				// when a session has no messages in the selected interval.
				var began, ended, activity sql.NullFloat64
				if err = tx.QueryRowContext(ctx, "SELECT started_at,ended_at,last_activity_at FROM sessions WHERE id=?", sid.String).Scan(&began, &ended, &activity); err != nil {
					return nil, nil, false, err
				}
				inWindow := false
				for _, v := range []sql.NullFloat64{began, ended, activity} {
					if v.Valid && v.Float64 >= lower && v.Float64 < upper {
						inWindow = true
					}
				}
				if !inWindow {
					continue
				}
			}
			projection := msgCols
			if pass == 1 {
				projection = make(map[string]bool, len(msgCols))
				for k, v := range msgCols {
					projection[k] = v
				}
				projection["content"] = false
			}
			for _, k := range keys {
				row, e := localHermesDateMessageByID(ctx, tx, projection, msgIndex, k.id, sid.String, k.stamp)
				if e != nil {
					return nil, nil, false, e
				}
				if e = localHermesPageBytes(&usedBytes, row.SessionID, row.Role, row.MessageUID, row.UserContent, row.DisplayKind.String); e != nil {
					return nil, nil, false, e
				}
				if usedBytes > maxBytes {
					return nil, nil, false, nil
				}
				messages = append(messages, row)
			}
			owner, e := localHermesDateSession(ctx, tx, sid.String, sessionCols)
			if e != nil {
				return nil, nil, false, e
			}
			if e = localHermesPageBytes(&usedBytes, owner.ID, owner.Title.String, owner.CWD.String, owner.GitRepoRoot.String, owner.GitBranch.String, owner.ParentSessionID.String); e != nil {
				return nil, nil, false, e
			}
			if usedBytes > maxBytes {
				return nil, nil, false, nil
			}
			sessions = append(sessions, owner)
		}
	}
	held, err := f.Stat()
	if err != nil {
		return nil, nil, false, ErrLocalHermesSnapshotChanged
	}
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(initial, held) || !os.SameFile(initial, current) || initial.Size() != held.Size() || initial.Size() != current.Size() || !initial.ModTime().Equal(held.ModTime()) || !initial.ModTime().Equal(current.ModTime()) {
		return nil, nil, false, ErrLocalHermesSnapshotChanged
	}
	if err = check(); err != nil {
		return nil, nil, false, err
	}
	if err = tx.Commit(); err != nil {
		return nil, nil, false, err
	}
	return messages, sessions, true, nil
}
