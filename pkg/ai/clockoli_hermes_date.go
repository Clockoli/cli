//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	localHermesDateMaxMessages = 100000
	localHermesDateMaxSessions = 4096
	localHermesDateMaxPriorIDs = 10000
)

// LocalHermesDateMessage is a native row in a half-open date window, or a
// tombstone for a previously observed ID removed from that window. A digest
// detects same-ID text edits without passing transcript content to callbacks.
// All callback pages are provisional until StreamLocalHermesDateRange returns nil.
type LocalHermesDateMessage struct {
	LocalHermesRow
	ContentDigest string `json:"-"`
	// UserContent is transient and only populated for bounded user-role rows.
	// Callers must sanitize it before any provider-visible use or persistence.
	UserContent       string `json:"-"`
	DisplayKind       sql.NullString
	CompressedSummary sql.NullInt64
	Deleted           bool
}

// StreamLocalHermesDateRange reads committed WAL data in one read-only pinned
// transaction without copying or sealing the source. priorIDs are native IDs
// previously published for this window: point-checking them detects updates,
// moves and deletions, including rows from sessions whose activity clock lags.
// Only bounded user content, metadata and content hashes reach callbacks;
// assistant/tool content is hashed but never exposed.
// The caller must replace/reconcile its window atomically after a nil return;
// this API does not supply a durable cross-invocation cursor. The fixed caps
// produce an error rather than pretending an oversized window is complete.
func StreamLocalHermesDateRange(ctx context.Context, path string, start, end time.Time, priorIDs []int64, messages func([]LocalHermesDateMessage) error, sessions func([]LocalHermesSessionRow) error) (readErr error) {
	defer func() {
		if readErr != nil && !errors.Is(readErr, context.Canceled) && !errors.Is(readErr, context.DeadlineExceeded) && !errors.Is(readErr, ErrLocalHermesSnapshotChanged) && !errors.Is(readErr, ErrLocalHermesInvalidMetadata) {
			readErr = errors.New("Hermes date read failed")
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if start.IsZero() || !start.Before(end) || len(priorIDs) > localHermesDateMaxPriorIDs {
		return localHermesInvalid("invalid Hermes date range or prior ID budget")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	initial, err := f.Stat()
	if err != nil {
		return err
	}
	if !initial.Mode().IsRegular() {
		return localHermesInvalid("Hermes main file is not regular")
	}
	identity, err := clockoliJSONLFileID(f, initial)
	if err != nil {
		return err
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
	if err := stable(); err != nil {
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
	checkOpened := func() error {
		return conn.Raw(func(raw any) error { return openCodeSQLiteOpenedMainFileMatches(raw, identity) })
	}
	if err := checkOpened(); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return localHermesPageError(ctx, err)
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	msgColumns, err := localHermesColumns(ctx, tx, "messages")
	if err != nil {
		return localHermesPageError(ctx, err)
	}
	sessionColumns, err := localHermesColumns(ctx, tx, "sessions")
	if err != nil {
		return localHermesPageError(ctx, err)
	}
	if err := localHermesValidateMessageIDs(ctx, tx); err != nil {
		return err
	}
	if err := localHermesValidateSessionIDs(ctx, tx); err != nil {
		return err
	}
	lower := float64(start.Unix()) + float64(start.Nanosecond())/1e9
	upper := float64(end.Unix()) + float64(end.Nanosecond())/1e9
	candidate := make(map[string]bool)
	// Session activity clocks cannot prove message completeness: a committed
	// message in an old session may leave last_activity_at stale. Require a
	// timestamp-leading range index or fail closed, never scan all history.
	timestampIndex, err := localHermesDateIndex(ctx, tx, "timestamp", "")
	if err != nil {
		return err
	}
	index, err := localHermesDateIndex(ctx, tx, "session_id", "timestamp")
	if err != nil {
		return err
	}
	query := "SELECT " + localHermesBoundedText("session_id") + " FROM messages INDEXED BY " + timestampIndex + " WHERE timestamp>=? AND timestamp<?"
	rows, err := tx.QueryContext(ctx, query, lower, upper)
	if err != nil {
		return localHermesPageError(ctx, err)
	}
	count := 0
	for rows.Next() {
		var id sql.NullString
		if err = rows.Scan(&id); err != nil {
			break
		}
		if !id.Valid || id.String == "" {
			err = localHermesInvalid("invalid Hermes message session identity")
			break
		}
		count++
		if count > localHermesDateMaxMessages {
			err = localHermesInvalid("Hermes message budget exceeded")
			break
		}
		candidate[id.String] = true
		if len(candidate) > localHermesDateMaxSessions {
			err = localHermesInvalid("Hermes session budget exceeded")
			break
		}
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return localHermesPageError(ctx, err)
	}
	ids := make([]string, 0, len(candidate))
	for id := range candidate {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	emitted := make(map[int64]bool)
	batch := make([]LocalHermesDateMessage, 0, localHermesMaxPageSize)
	emit := func() error {
		if len(batch) == 0 || messages == nil {
			batch = batch[:0]
			return nil
		}
		if e := stable(); e != nil {
			return e
		}
		if e := messages(batch); e != nil {
			return e
		}
		batch = batch[:0]
		return nil
	}
	// Per-session range predicates use the composite index. No global sort of
	// message content or unconstrained full-history projection occurs.
	for _, id := range ids {
		if len(id) > localHermesMaxFieldBytes {
			return localHermesInvalid("Hermes session ID too large")
		}
		q := "SELECT id, " + localHermesBoundedText("session_id") + ", " + localHermesBoundedText("role") + ", timestamp"
		if msgColumns["message_uid"] {
			q += ", " + localHermesBoundedText("message_uid") + ", octet_length(message_uid)"
		} else {
			q += ", NULL, NULL"
		}
		if msgColumns["content"] {
			q += ", CASE WHEN octet_length(content)<=? THEN content ELSE NULL END, octet_length(content)"
		} else {
			q += ", NULL, NULL"
		}
		if msgColumns["display_kind"] {
			q += ", " + localHermesBoundedText("display_kind") + ", octet_length(display_kind)"
		} else {
			q += ", NULL, NULL"
		}
		if msgColumns["_compressed_summary"] {
			q += ", _compressed_summary"
		} else {
			q += ", NULL"
		}
		q += " FROM messages INDEXED BY " + index + " WHERE session_id=? AND timestamp>=? AND timestamp<? ORDER BY timestamp,id"
		var mr *sql.Rows
		if msgColumns["content"] {
			mr, err = tx.QueryContext(ctx, q, localHermesMaxFieldBytes, id, lower, upper)
		} else {
			mr, err = tx.QueryContext(ctx, q, id, lower, upper)
		}
		if err != nil {
			return localHermesPageError(ctx, err)
		}
		for mr.Next() {
			var row LocalHermesDateMessage
			var stamp sql.NullFloat64
			var uid, content sql.NullString
			var uidSize, contentSize, displaySize sql.NullInt64
			if err = mr.Scan(&row.ID, &row.SessionID, &row.Role, &stamp, &uid, &uidSize, &content, &contentSize, &row.DisplayKind, &displaySize, &row.CompressedSummary); err != nil {
				break
			}
			if row.SessionID != id || row.Role == "" || !stamp.Valid || len(row.Role) > localHermesMaxFieldBytes || len(uid.String) > localHermesMaxFieldBytes || uidSize.Valid && uidSize.Int64 > localHermesMaxFieldBytes || displaySize.Valid && displaySize.Int64 > localHermesMaxFieldBytes || contentSize.Valid && contentSize.Int64 > localHermesMaxFieldBytes {
				err = localHermesInvalid("invalid or oversized Hermes message metadata")
				break
			}
			row.Timestamp, err = localHermesPageTime(stamp.Float64)
			if err != nil {
				break
			}
			row.MessageUID = uid.String
			if content.Valid {
				digest := sha256.Sum256([]byte(content.String))
				row.ContentDigest = hex.EncodeToString(digest[:])
				if row.Role == "user" && !row.DisplayKind.Valid && (!row.CompressedSummary.Valid || row.CompressedSummary.Int64 == 0) {
					row.UserContent = content.String
				}
			}
			if !emitted[row.ID] {
				emitted[row.ID] = true
				batch = append(batch, row)
				if len(emitted) > localHermesDateMaxMessages {
					err = localHermesInvalid("Hermes message budget exceeded")
					break
				}
				if len(batch) == localHermesMaxPageSize {
					err = emit()
					if err != nil {
						break
					}
				}
			}
		}
		if err == nil {
			err = mr.Err()
		}
		_ = mr.Close()
		if err != nil {
			return localHermesPageError(ctx, err)
		}
	}
	// Check prior identities even if their old session has fallen outside the
	// session expression index or the row was deleted/reassigned.
	for _, id := range priorIDs {
		if id <= 0 {
			return localHermesInvalid("invalid prior Hermes message ID")
		}
		if emitted[id] {
			continue
		}
		var stamp sql.NullFloat64
		e := tx.QueryRowContext(ctx, "SELECT timestamp FROM messages WHERE id=?", id).Scan(&stamp)
		if e != nil && e != sql.ErrNoRows {
			return localHermesPageError(ctx, e)
		}
		// A row no longer inside this window is a tombstone. If it is still in
		// the window but was excluded by candidate discovery, fail closed.
		if e == nil && stamp.Valid && stamp.Float64 >= lower && stamp.Float64 < upper {
			return localHermesInvalid("Hermes candidate discovery incomplete")
		}
		emitted[id] = true
		batch = append(batch, LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: id}, Deleted: true})
		if len(batch) == localHermesMaxPageSize {
			if err := emit(); err != nil {
				return err
			}
		}
	}
	if err := emit(); err != nil {
		return err
	}
	// Session metadata and cumulative usage are read under the same snapshot.
	// Include prior-session ownership only through selected native message rows.
	sessionBatch := make([]LocalHermesSessionRow, 0, localHermesMaxPageSize)
	for _, id := range ids {
		row, e := localHermesDateSession(ctx, tx, id, sessionColumns)
		if e != nil {
			return e
		}
		sessionBatch = append(sessionBatch, row)
		if len(sessionBatch) == localHermesMaxPageSize {
			if e := stable(); e != nil {
				return e
			}
			if sessions != nil {
				if e := sessions(sessionBatch); e != nil {
					return e
				}
			}
			sessionBatch = sessionBatch[:0]
		}
	}
	if len(sessionBatch) > 0 && sessions != nil {
		if err := stable(); err != nil {
			return err
		}
		if err := sessions(sessionBatch); err != nil {
			return err
		}
	}
	if err := stable(); err != nil {
		return err
	}
	if err := checkOpened(); err != nil {
		return err
	}
	return localHermesPageError(ctx, tx.Commit())
}

func localHermesDateIndex(ctx context.Context, tx *sql.Tx, first, second string) (string, error) {
	// Reject partial indexes: their predicate may omit qualifying messages.
	rows, err := tx.QueryContext(ctx, "SELECT name FROM pragma_index_list('messages') WHERE octet_length(name)<=256 AND partial=0 LIMIT 64")
	if err != nil {
		return "", localHermesPageError(ctx, err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			break
		}
		names = append(names, name)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return "", localHermesPageError(ctx, err)
	}
	for _, name := range names {
		quoted := "\"" + strings.ReplaceAll(name, "\"", "\"\"") + "\""
		cols, e := tx.QueryContext(ctx, "SELECT name FROM pragma_index_info("+quoted+") ORDER BY seqno LIMIT 2")
		if e != nil {
			return "", localHermesPageError(ctx, e)
		}
		var got []string
		for cols.Next() {
			var col sql.NullString
			if e = cols.Scan(&col); e != nil {
				break
			}
			got = append(got, col.String)
		}
		if e == nil {
			e = cols.Err()
		}
		_ = cols.Close()
		if e != nil {
			return "", localHermesPageError(ctx, e)
		}
		if len(got) > 0 && got[0] == first && (second == "" && (len(got) == 1 || len(got) == 2 && got[1] == "id") || second != "" && len(got) >= 2 && got[1] == second) {
			return quoted, nil
		}
	}
	return "", localHermesInvalid("Hermes required date index unavailable; stale session activity cannot prove completeness")
}

func localHermesDateSession(ctx context.Context, tx *sql.Tx, id string, columns map[string]bool) (LocalHermesSessionRow, error) {
	names := []string{"started_at", "ended_at", "last_activity_at", "input_tokens", "cache_write_tokens", "cache_read_tokens", "output_tokens", "reasoning_tokens", "title", "cwd", "git_repo_root", "git_branch", "parent_session_id", "created_source"}
	projection := []string{localHermesBoundedText("id")}
	for _, name := range names {
		if columns[name] {
			invalid := "-1"
			if name == "started_at" || name == "ended_at" || name == "last_activity_at" {
				invalid = "0"
			}
			projection = append(projection, "CASE WHEN "+name+" IS NULL OR octet_length("+name+") <= 65536 THEN "+name+" ELSE "+invalid+" END")
		} else {
			projection = append(projection, "NULL")
		}
	}
	var row LocalHermesSessionRow
	err := tx.QueryRowContext(ctx, "SELECT "+strings.Join(projection, ",")+" FROM sessions WHERE id=?", id).Scan(&row.ID, &row.StartedAt, &row.EndedAt, &row.LastActivityAt, &row.InputTokens, &row.CacheWriteTokens, &row.CacheReadTokens, &row.OutputTokens, &row.ReasoningTokens, &row.Title, &row.CWD, &row.GitRepoRoot, &row.GitBranch, &row.ParentSessionID, &row.CreatedSource)
	if err != nil {
		return row, localHermesPageError(ctx, err)
	}
	if row.ID != id {
		return row, localHermesInvalid("invalid Hermes session identity")
	}
	for _, stamp := range []sql.NullFloat64{row.StartedAt, row.EndedAt, row.LastActivityAt} {
		if stamp.Valid {
			if _, err = localHermesPageTime(stamp.Float64); err != nil {
				return row, err
			}
		}
	}
	for _, n := range []sql.NullInt64{row.InputTokens, row.CacheWriteTokens, row.CacheReadTokens, row.OutputTokens, row.ReasoningTokens} {
		if n.Valid && n.Int64 < 0 {
			return row, localHermesInvalid("invalid Hermes usage")
		}
	}
	return row, nil
}
