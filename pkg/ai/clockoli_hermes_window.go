//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"time"

	"github.com/Clockoli/cli/internal/hermesinput"
)

// The legacy writer used the CLI origin with no creator field for
// local sessions. This only qualifies a source for further evidence checks.
const legacyCLIOrigin = "(created_source IS NULL AND source='cli')"

// StreamHermesWindow pins one committed WAL view. A writer can keep using the
// database. Only replacement of the opened file, not a WAL append, breaks the
// identity check. The caller stages pages and publishes only after success.
func StreamHermesWindow(ctx context.Context, path string, start, end time.Time, directOnly bool, visit func([]LocalHermesDateMessage, []LocalHermesSessionRow) error) error {
	return streamHermesWindow(ctx, path, start, end, directOnly, visit, nil, nil)
}
func streamHermesWindow(ctx context.Context, path string, start, end time.Time, directOnly bool, visit func([]LocalHermesDateMessage, []LocalHermesSessionRow) error, inspect func(*sql.Tx, LocalHermesDateMessage) error, finish func(*sql.Tx) error) error {
	if start.IsZero() || !start.Before(end) || visit == nil {
		return localHermesInvalid("invalid window")
	}
	return withHermesReadTx(ctx, path, func(tx *sql.Tx) error {
		return streamHermesWindowTx(ctx, tx, start, end, directOnly, visit, inspect, finish)
	})
}

func withHermesReadTx(ctx context.Context, path string, read func(*sql.Tx) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	initial, err := f.Stat()
	if err != nil || !initial.Mode().IsRegular() {
		return localHermesInvalid("invalid source")
	}
	identity, err := clockoliJSONLFileID(f, initial)
	if err != nil {
		return err
	}
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	check := func() error {
		return conn.Raw(func(raw any) error { return openCodeSQLiteOpenedMainFileMatches(raw, identity) })
	}
	if err = check(); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = read(tx); err != nil {
		return err
	}
	if err = check(); err != nil {
		return err
	}
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(initial, current) {
		return errors.New("Hermes source replaced")
	}
	return tx.Commit()
}

func streamHermesWindowTx(ctx context.Context, tx *sql.Tx, start, end time.Time, directOnly bool, visit func([]LocalHermesDateMessage, []LocalHermesSessionRow) error, inspect func(*sql.Tx, LocalHermesDateMessage) error, finish func(*sql.Tx) error) error {
	var err error
	// An empty, initialized history needs neither of the range indexes.
	var empty bool
	if err = tx.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM sessions) AND NOT EXISTS(SELECT 1 FROM messages)").Scan(&empty); err != nil {
		return err
	}
	if empty {
		if finish != nil {
			return finish(tx)
		}
		return nil
	}
	mi, err := localHermesDateIndex(ctx, tx, "session_id", "timestamp")
	if err != nil {
		return err
	}
	si, err := localHermesEffectiveActivityIndex(ctx, tx)
	if err != nil {
		return err
	}
	mc, err := localHermesColumns(ctx, tx, "messages")
	if err != nil {
		return err
	}
	sc, err := localHermesColumns(ctx, tx, "sessions")
	if err != nil {
		return err
	}
	lo, hi := float64(start.UnixMilli())/1000, float64(end.UnixMilli())/1000
	col := func(name string) string {
		if mc[name] {
			return name
		}
		return "NULL"
	}
	direct := "role='user' AND " + col("display_kind") + " IS NULL AND coalesce(" + col("_compressed_summary") + ",0)=0"
	// The second index probe catches a late message under stale session metadata.
	// It touches only session ids and the covering (session_id,timestamp) index.
	selection := "SELECT id FROM sessions INDEXED BY " + si + " WHERE COALESCE(last_activity_at,started_at)>=? UNION ALL SELECT s.id FROM sessions s WHERE (COALESCE(s.last_activity_at,s.started_at)<? OR COALESCE(s.last_activity_at,s.started_at) IS NULL) AND EXISTS(SELECT 1 FROM messages AS m INDEXED BY " + mi + " WHERE m.session_id=s.id AND m.timestamp>=? AND m.timestamp<?)"
	idsQuery := "SELECT id FROM (" + selection + ")"
	if directOnly && sc["created_source"] {
		legacy := "p.created_source IS NULL"
		if sc["source"] {
			legacy = legacyCLIOrigin
		}
		idsQuery = "SELECT eligible.id,p.created_source FROM (" + selection + ") AS eligible JOIN sessions p ON p.id=eligible.id WHERE p.created_source IN ('tui','unknown') OR " + legacy
	}
	ids, err := tx.QueryContext(ctx, idsQuery+" ORDER BY 1", lo, lo, lo, hi)
	if err != nil {
		return err
	}
	defer ids.Close()
	query := "SELECT id,timestamp,role," + col("message_uid") + ",CASE WHEN " + direct + " THEN " + col("content") + " END," + col("display_kind") + "," + col("_compressed_summary") + " FROM messages INDEXED BY " + mi + " WHERE session_id=? AND timestamp>=? AND timestamp<?"
	if directOnly {
		query += " AND " + direct
	}
	query += " ORDER BY timestamp,id"
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer stmt.Close()
	const n = 200
	msgs := make([]LocalHermesDateMessage, 0, n)
	owners := make([]LocalHermesSessionRow, 0, n)
	flush := func() error {
		if len(msgs)+len(owners) == 0 {
			return nil
		}
		if e := visit(msgs, owners); e != nil {
			return e
		}
		msgs = make([]LocalHermesDateMessage, 0, n)
		owners = make([]LocalHermesSessionRow, 0, n)
		return nil
	}
	for ids.Next() {
		var sid string
		var origin sql.NullString
		fields := []any{&sid}
		if directOnly && sc["created_source"] {
			fields = append(fields, &origin)
		}
		if err = ids.Scan(fields...); err != nil || sid == "" || len(sid) > localHermesMaxFieldBytes {
			return localHermesInvalid("invalid session")
		}
		var proof map[int64]bool
		if origin.String == "unknown" {
			proof, err = hermesinput.Deliveries(ctx, tx, sid, lo, hi)
			if err != nil {
				return err
			}
			if len(proof) == 0 {
				continue
			}
		}
		rows, e := stmt.QueryContext(ctx, sid, lo, hi)
		if e != nil {
			return e
		}
		found := false
		for rows.Next() {
			var m LocalHermesDateMessage
			var uid, text sql.NullString
			var stamp float64
			if e = rows.Scan(&m.ID, &stamp, &m.Role, &uid, &text, &m.DisplayKind, &m.CompressedSummary); e != nil {
				break
			}
			if origin.String == "unknown" && !proof[m.ID] {
				continue
			}
			if m.ID <= 0 || len(uid.String) > localHermesMaxFieldBytes || m.Role == "" || len(m.Role) > localHermesMaxFieldBytes {
				e = localHermesInvalid("invalid message metadata")
				break
			}
			m.SessionID = sid
			m.MessageUID = uid.String
			m.Timestamp, e = localHermesPageTime(stamp)
			if e != nil {
				break
			}
			if text.Valid {
				h := sha256.Sum256([]byte(text.String))
				m.ContentDigest = hex.EncodeToString(h[:])
			}
			if inspect != nil && sc["source"] && sc["end_reason"] && mc["tool_name"] && mc["tool_call_id"] {
				if e = inspect(tx, m); e != nil {
					break
				}
			}
			found = true
			msgs = append(msgs, m)
			if len(msgs)+len(owners) == n {
				if e = flush(); e != nil {
					break
				}
			}
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return e
		}
		if directOnly && !found {
			continue
		}
		owner, e := localHermesDateSession(ctx, tx, sid, sc)
		if e != nil {
			return e
		}
		if !found {
			keep := false
			for _, v := range []sql.NullFloat64{owner.StartedAt, owner.EndedAt, owner.LastActivityAt} {
				if v.Valid && v.Float64 >= lo && v.Float64 < hi {
					keep = true
				}
			}
			if !keep {
				continue
			}
		}
		owners = append(owners, owner)
		if len(msgs)+len(owners) == n {
			if e = flush(); e != nil {
				return e
			}
		}
	}
	if err = ids.Err(); err != nil {
		return err
	}
	ids.Close()
	if err = flush(); err != nil {
		return err
	}
	if finish != nil {
		if err = finish(tx); err != nil {
			return err
		}
	}
	return nil
}
