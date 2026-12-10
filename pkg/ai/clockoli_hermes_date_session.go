//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"time"
)

// LocalHermesSessionDateCursor is an invocation-local progress token. Persist
// only with provisional evidence: a later WAL snapshot may have edited earlier
// rows. Phase complete proves only that both indexed session passes finished;
// it does not prove an immutable history across invocations.
type LocalHermesSessionDateCursor struct {
	Phase            string  `json:"-"`
	Activity         float64 `json:"-"`
	SessionID        string  `json:"-"`
	MessageTimestamp float64 `json:"-"`
	MessageID        int64   `json:"-"`
}

// ReadLocalHermesSessionDatePage seeks one session and at most 256 messages.
// The active pass uses the installed effective-activity index. The fallback
// walks session identities through the primary-key index, including stale
// activity clocks, and never reports complete until that walk is exhausted.
// A caller must preserve the cursor and provisional rows between invocations,
// recheck changed source snapshots, and never publish a partial sweep.
func ReadLocalHermesSessionDatePage(ctx context.Context, path string, start, end time.Time, after LocalHermesSessionDateCursor) (out []LocalHermesDateMessage, owners []LocalHermesSessionRow, next LocalHermesSessionDateCursor, complete bool, readErr error) {
	next = after
	defer func() {
		if readErr != nil {
			out = nil
			owners = nil
			next = after
			complete = false
			if !errors.Is(readErr, context.Canceled) && !errors.Is(readErr, context.DeadlineExceeded) && !errors.Is(readErr, ErrLocalHermesInvalidMetadata) && !errors.Is(readErr, ErrLocalHermesSnapshotChanged) {
				readErr = errors.New("Hermes date page read failed")
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, nil, after, false, err
	}
	if start.IsZero() || !start.Before(end) || after.MessageID < 0 || after.MessageTimestamp < 0 || after.Activity < 0 || (after.Phase != "" && after.Phase != "active" && after.Phase != "fallback" && after.Phase != "complete") || (after.MessageID > 0 && after.SessionID == "") {
		return nil, nil, after, false, localHermesInvalid("invalid Hermes session date cursor")
	}
	if after.Phase == "complete" {
		return nil, nil, after, true, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, after, false, err
	}
	defer f.Close()
	initial, err := f.Stat()
	if err != nil {
		return nil, nil, after, false, err
	}
	if !initial.Mode().IsRegular() {
		return nil, nil, after, false, localHermesInvalid("Hermes main file is not regular")
	}
	identity, err := clockoliJSONLFileID(f, initial)
	if err != nil {
		return nil, nil, after, false, err
	}
	stable := func() error {
		held, e := f.Stat()
		if e != nil {
			return ErrLocalHermesSnapshotChanged
		}
		current, e := os.Stat(path)
		if e != nil {
			return ErrLocalHermesSnapshotChanged
		}
		if !os.SameFile(initial, held) || !os.SameFile(initial, current) || initial.Size() != held.Size() || initial.Size() != current.Size() || !initial.ModTime().Equal(held.ModTime()) || !initial.ModTime().Equal(current.ModTime()) {
			return ErrLocalHermesSnapshotChanged
		}
		return ctx.Err()
	}
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return nil, nil, after, false, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, after, false, err
	}
	defer conn.Close()
	check := func() error {
		return conn.Raw(func(raw any) error { return openCodeSQLiteOpenedMainFileMatches(raw, identity) })
	}
	if err = check(); err != nil {
		return nil, nil, after, false, err
	}
	if _, err = conn.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return nil, nil, after, false, err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, after, false, err
	}
	defer tx.Rollback()
	msgCols, err := localHermesColumns(ctx, tx, "messages")
	if err != nil {
		return nil, nil, after, false, err
	}
	sessionCols, err := localHermesColumns(ctx, tx, "sessions")
	if err != nil {
		return nil, nil, after, false, err
	}
	msgIndex, err := localHermesDateIndex(ctx, tx, "session_id", "timestamp")
	if err != nil {
		return nil, nil, after, false, err
	}
	lower := float64(start.Unix()) + float64(start.Nanosecond())/1e9
	upper := float64(end.Unix()) + float64(end.Nanosecond())/1e9
	phase := after.Phase
	if phase == "" {
		phase = "active"
	}
	// The effective-activity expression must exactly match the installed index.
	var activeIndex string
	if phase == "active" {
		activeIndex, err = localHermesEffectiveActivityIndex(ctx, tx)
		if err != nil {
			return nil, nil, after, false, err
		}
	}
	next = after
	next.Phase = phase
	var sid sql.NullString
	var activity sql.NullFloat64
	if after.MessageID > 0 {
		sid = sql.NullString{String: after.SessionID, Valid: true}
	} else if phase == "active" {
		q := "SELECT CASE WHEN octet_length(id)<=? THEN id ELSE NULL END,COALESCE(last_activity_at,started_at) FROM sessions INDEXED BY " + activeIndex + " WHERE COALESCE(last_activity_at,started_at)>=? AND (COALESCE(last_activity_at,started_at)>? OR (COALESCE(last_activity_at,started_at)=? AND id>?)) ORDER BY COALESCE(last_activity_at,started_at),id LIMIT 1"
		err = tx.QueryRowContext(ctx, q, localHermesMaxFieldBytes, lower, after.Activity, after.Activity, after.SessionID).Scan(&sid, &activity)
		if err == sql.ErrNoRows {
			next = LocalHermesSessionDateCursor{Phase: "fallback"}
			err = nil
		} else if err != nil {
			return nil, nil, after, false, err
		}
		if sid.Valid {
			next.Activity = activity.Float64
			next.SessionID = sid.String
		}
	} else {
		q := "SELECT CASE WHEN octet_length(id)<=? THEN id ELSE NULL END FROM sessions WHERE id>? ORDER BY id LIMIT 1"
		err = tx.QueryRowContext(ctx, q, localHermesMaxFieldBytes, after.SessionID).Scan(&sid)
		if err == sql.ErrNoRows {
			next = LocalHermesSessionDateCursor{Phase: "complete"}
			complete = true
			err = nil
		} else if err != nil {
			return nil, nil, after, false, err
		}
		if sid.Valid {
			next.SessionID = sid.String
		}
	}
	if sid.Valid && sid.String == "" {
		return nil, nil, after, false, localHermesInvalid("invalid Hermes session identity")
	}
	if !sid.Valid && !complete && next.Phase == phase {
		return nil, nil, after, false, localHermesInvalid("oversized Hermes session identity")
	}
	if sid.Valid {
		// In fallback, skip already-visited active sessions, but still advance the
		// primary-key cursor. A stale clock cannot hide a qualifying message.
		use := phase == "active"
		if !use {
			var effective sql.NullFloat64
			err = tx.QueryRowContext(ctx, "SELECT COALESCE(last_activity_at,started_at) FROM sessions WHERE id=?", sid.String).Scan(&effective)
			if err != nil {
				return nil, nil, after, false, err
			}
			use = !effective.Valid || effective.Float64 < lower
		}
		if use {
			q := "SELECT id,timestamp FROM messages INDEXED BY " + msgIndex + " WHERE session_id=? AND timestamp>=? AND timestamp<? AND (timestamp>? OR (timestamp=? AND id>?)) ORDER BY timestamp,id LIMIT ?"
			rows, e := tx.QueryContext(ctx, q, sid.String, lower, upper, after.MessageTimestamp, after.MessageTimestamp, after.MessageID, localHermesMaxPageSize+1)
			if e != nil {
				return nil, nil, after, false, e
			}
			type key struct {
				id    int64
				stamp float64
			}
			keys := make([]key, 0, localHermesMaxPageSize+1)
			for rows.Next() {
				var k key
				if e = rows.Scan(&k.id, &k.stamp); e != nil {
					break
				}
				if k.id <= 0 {
					e = localHermesInvalid("invalid Hermes message identity")
					break
				}
				keys = append(keys, k)
			}
			if e == nil {
				e = rows.Err()
			}
			_ = rows.Close()
			if e != nil {
				return nil, nil, after, false, e
			}
			more := len(keys) > localHermesMaxPageSize
			if more {
				keys = keys[:localHermesMaxPageSize]
			}
			usedBytes := 0
			projection := msgCols
			if phase == "fallback" {
				// The stale-session audit is metadata-only, even for matching rows.
				projection = make(map[string]bool, len(msgCols))
				for name, present := range msgCols {
					projection[name] = present
				}
				projection["content"] = false
			}
			for _, k := range keys {
				row, e := localHermesDateMessageByID(ctx, tx, projection, msgIndex, k.id, sid.String, k.stamp)
				if e != nil {
					return nil, nil, after, false, e
				}
				if e = localHermesPageBytes(&usedBytes, row.SessionID, row.Role, row.MessageUID, row.UserContent, row.DisplayKind.String); e != nil {
					return nil, nil, after, false, e
				}
				out = append(out, row)
			}
			if len(keys) > 0 {
				owner, e := localHermesDateSession(ctx, tx, sid.String, sessionCols)
				if e != nil {
					return nil, nil, after, false, e
				}
				if e = localHermesPageBytes(&usedBytes, owner.ID, owner.Title.String, owner.CWD.String, owner.GitRepoRoot.String, owner.GitBranch.String, owner.ParentSessionID.String); e != nil {
					return nil, nil, after, false, e
				}
				owners = append(owners, owner)
			}
			if more {
				k := keys[len(keys)-1]
				next.MessageTimestamp = k.stamp
				next.MessageID = k.id
				next.SessionID = sid.String
				// The active ordering key must remain pinned while a session is paged.
				if phase == "active" {
					next.Activity = activity.Float64
					if after.MessageID > 0 {
						next.Activity = after.Activity
					}
				}
			} else {
				next.MessageTimestamp = 0
				next.MessageID = 0
			}
		}
	}
	if err = stable(); err != nil {
		return nil, nil, after, false, err
	}
	if err = check(); err != nil {
		return nil, nil, after, false, err
	}
	if err = tx.Commit(); err != nil {
		return nil, nil, after, false, err
	}
	return out, owners, next, complete, nil
}

// Inspect the catalog without executing any index DDL against the source.
func localHermesEffectiveActivityIndex(ctx context.Context, tx *sql.Tx) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT l.name,s.sql FROM pragma_index_list('sessions') AS l JOIN sqlite_schema AS s ON s.name=l.name WHERE l.partial=0 AND octet_length(l.name)<=256 AND octet_length(s.sql)<=4096 LIMIT 64`)
	if err != nil {
		return "", localHermesPageError(ctx, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, definition string
		if err = rows.Scan(&name, &definition); err != nil {
			return "", localHermesPageError(ctx, err)
		}
		normalized := strings.ToLower(strings.Join(strings.Fields(definition), ""))
		if !strings.Contains(normalized, "coalesce(last_activity_at,started_at)") {
			continue
		}
		var cid int
		if e := tx.QueryRowContext(ctx, "SELECT cid FROM pragma_index_info(?) WHERE seqno=0", name).Scan(&cid); e != nil {
			return "", localHermesPageError(ctx, e)
		}
		if cid != -2 {
			continue
		}
		return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`, nil
	}
	if err = rows.Err(); err != nil {
		return "", localHermesPageError(ctx, err)
	}
	return "", localHermesInvalid("Hermes effective activity index unavailable")
}
