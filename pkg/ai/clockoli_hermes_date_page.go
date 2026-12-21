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
)

// LocalHermesDateCursor is a timestamp/row-ID keyset cursor. An empty cursor
// starts a sweep. Persist it only after the entire returned page is committed.
// Each call takes a fresh WAL snapshot: a writer can edit/delete earlier rows
// between pages. Repeat sweeps and reconcile retained native IDs to detect
// updates and removals; pages alone are NOT one atomic whole-window snapshot.
// The caller must verify source identity across calls (including replacement).
type LocalHermesDateCursor struct {
	Timestamp float64
	ID        int64
}

// ReadLocalHermesDatePage reads at most 256 native rows and their owning
// sessions from a read-only WAL transaction. It needs both a timestamp-leading
// index for complete candidate selection (even with stale session clocks) and
// a (session_id,timestamp) index for the per-session message seek. A native
// installation without the first index is unsupported: no full-history scan,
// source schema modification, or false completeness fallback is attempted.
// The caller reconciles deletions after a complete sweep against its retained
// native IDs; this API does not read all prior IDs or cap total history size.
func ReadLocalHermesDatePage(ctx context.Context, path string, start, end time.Time, after LocalHermesDateCursor) (out []LocalHermesDateMessage, owners []LocalHermesSessionRow, next LocalHermesDateCursor, complete bool, readErr error) {
	next = after
	defer func() {
		if readErr != nil {
			out, owners, next, complete = nil, nil, after, false
			if !errors.Is(readErr, context.Canceled) && !errors.Is(readErr, context.DeadlineExceeded) && !errors.Is(readErr, ErrLocalHermesInvalidMetadata) && !errors.Is(readErr, ErrLocalHermesSnapshotChanged) {
				readErr = errors.New("Hermes date page read failed")
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, nil, after, false, err
	}
	if start.IsZero() || !start.Before(end) || after.ID < 0 || after.Timestamp < 0 || (after.ID == 0) != (after.Timestamp == 0) {
		return nil, nil, after, false, localHermesInvalid("invalid Hermes date cursor or range")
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
		if err := ctx.Err(); err != nil {
			return err
		}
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
		return nil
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
	checkOpened := func() error {
		return conn.Raw(func(raw any) error { return openCodeSQLiteOpenedMainFileMatches(raw, identity) })
	}
	if err = checkOpened(); err != nil {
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
	timeIndex, err := localHermesDateIndex(ctx, tx, "timestamp", "")
	if err != nil {
		return nil, nil, after, false, err
	}
	sessionIndex, err := localHermesDateIndex(ctx, tx, "session_id", "timestamp")
	if err != nil {
		return nil, nil, after, false, err
	}
	lower := float64(start.Unix()) + float64(start.Nanosecond())/1e9
	upper := float64(end.Unix()) + float64(end.Nanosecond())/1e9
	// LIMIT bounds candidates even when every row shares one timestamp.
	q := "SELECT id," + localHermesBoundedText("session_id") + ",timestamp FROM messages INDEXED BY " + timeIndex + " WHERE timestamp>=? AND timestamp<? AND (timestamp>? OR (timestamp=? AND id>?)) ORDER BY timestamp,id LIMIT ?"
	rows, err := tx.QueryContext(ctx, q, lower, upper, after.Timestamp, after.Timestamp, after.ID, localHermesMaxPageSize+1)
	if err != nil {
		return nil, nil, after, false, err
	}
	type candidate struct {
		id      int64
		session string
		stamp   float64
	}
	found := make([]candidate, 0, localHermesMaxPageSize+1)
	for rows.Next() {
		var c candidate
		var sid sql.NullString
		if err = rows.Scan(&c.id, &sid, &c.stamp); err != nil {
			break
		}
		if c.id <= 0 || !sid.Valid || sid.String == "" || len(sid.String) > localHermesMaxFieldBytes {
			err = localHermesInvalid("invalid Hermes candidate metadata")
			break
		}
		c.session = sid.String
		found = append(found, c)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return nil, nil, after, false, err
	}
	complete = len(found) <= localHermesMaxPageSize
	if !complete {
		found = found[:localHermesMaxPageSize]
	}
	seenSession := make(map[string]bool)
	usedBytes := 0
	for _, c := range found {
		row, e := localHermesDateMessageByID(ctx, tx, msgCols, sessionIndex, c.id, c.session, c.stamp)
		if e != nil {
			return nil, nil, after, false, e
		}
		if e = localHermesPageBytes(&usedBytes, row.SessionID, row.Role, row.MessageUID, row.UserContent, row.DisplayKind.String); e != nil {
			return nil, nil, after, false, e
		}
		out = append(out, row)
		if !seenSession[c.session] {
			owner, e := localHermesDateSession(ctx, tx, c.session, sessionCols)
			if e != nil {
				return nil, nil, after, false, e
			}
			if e = localHermesPageBytes(&usedBytes, owner.ID, owner.Title.String, owner.CWD.String, owner.GitRepoRoot.String, owner.GitBranch.String, owner.ParentSessionID.String); e != nil {
				return nil, nil, after, false, e
			}
			owners = append(owners, owner)
			seenSession[c.session] = true
		}
		next = LocalHermesDateCursor{Timestamp: c.stamp, ID: c.id}
	}
	if err = stable(); err != nil {
		return nil, nil, after, false, err
	}
	if err = checkOpened(); err != nil {
		return nil, nil, after, false, err
	}
	if err = tx.Commit(); err != nil {
		return nil, nil, after, false, err
	}
	return out, owners, next, complete, nil
}

func localHermesDateMessageByID(ctx context.Context, tx *sql.Tx, cols map[string]bool, index string, id int64, session string, stamp float64) (LocalHermesDateMessage, error) {
	q := "SELECT id," + localHermesBoundedText("session_id") + "," + localHermesBoundedText("role") + ",timestamp"
	if cols["message_uid"] {
		q += "," + localHermesBoundedText("message_uid") + ",octet_length(message_uid)"
	} else {
		q += ",NULL,NULL"
	}
	if cols["content"] {
		q += ",CASE WHEN octet_length(content)<=? THEN content ELSE NULL END,octet_length(content)"
	} else {
		q += ",NULL,NULL"
	}
	if cols["display_kind"] {
		q += "," + localHermesBoundedText("display_kind") + ",octet_length(display_kind)"
	} else {
		q += ",NULL,NULL"
	}
	if cols["_compressed_summary"] {
		q += ",_compressed_summary"
	} else {
		q += ",NULL"
	}
	q += " FROM messages INDEXED BY " + index + " WHERE session_id=? AND timestamp=? AND id=?"
	args := []any{session, stamp, id}
	if cols["content"] {
		args = append([]any{localHermesMaxFieldBytes}, args...)
	}
	var row LocalHermesDateMessage
	var ts sql.NullFloat64
	var uid, content sql.NullString
	var uidSize, contentSize, displaySize sql.NullInt64
	err := tx.QueryRowContext(ctx, q, args...).Scan(&row.ID, &row.SessionID, &row.Role, &ts, &uid, &uidSize, &content, &contentSize, &row.DisplayKind, &displaySize, &row.CompressedSummary)
	if err != nil {
		return row, localHermesPageError(ctx, err)
	}
	if row.ID != id || row.SessionID != session || row.Role == "" || !ts.Valid || ts.Float64 != stamp || len(row.Role) > localHermesMaxFieldBytes || uidSize.Valid && uidSize.Int64 > localHermesMaxFieldBytes || displaySize.Valid && displaySize.Int64 > localHermesMaxFieldBytes || contentSize.Valid && contentSize.Int64 > localHermesMaxFieldBytes {
		return row, localHermesInvalid("invalid or oversized Hermes message metadata")
	}
	row.Timestamp, err = localHermesPageTime(stamp)
	if err != nil {
		return row, err
	}
	row.MessageUID = uid.String
	if content.Valid {
		digest := sha256.Sum256([]byte(content.String))
		row.ContentDigest = hex.EncodeToString(digest[:])
		if row.Role == "user" && !row.DisplayKind.Valid && (!row.CompressedSummary.Valid || row.CompressedSummary.Int64 == 0) {
			row.UserContent = content.String
		}
	}
	return row, nil
}
