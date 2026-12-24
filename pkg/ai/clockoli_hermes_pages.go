//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	localHermesMaxPageSize      = 256
	localHermesMaxFieldBytes    = 64 * 1024
	localHermesMaxPageBytes     = 4 * 1024 * 1024
	localHermesMaxSchemaColumns = 256
	localHermesMaxSchemaBytes   = 64 * 1024
)

func localHermesInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrLocalHermesInvalidMetadata, fmt.Sprintf(format, args...))
}

// The fixed column names passed here are not user input. Guard the projection
// in SQLite so an oversized value is never copied into a Go row or cursor.
func localHermesBoundedText(column string) string {
	return fmt.Sprintf("CASE WHEN octet_length(%s) <= %d THEN %s ELSE NULL END", column, localHermesMaxFieldBytes, column)
}

func localHermesPageBytes(used *int, fields ...string) error {
	for _, field := range fields {
		if len(field) > localHermesMaxFieldBytes || len(field) > localHermesMaxPageBytes-*used {
			return localHermesInvalid("Hermes metadata byte limit exceeded")
		}
		*used += len(field)
	}
	return nil
}

// Sum the selected page's metadata lengths before projecting any row into Go.
// Each term is capped, so even malformed lengths cannot overflow SUM.
func localHermesPreflightBytes(ctx context.Context, tx *sql.Tx, pageQuery string, after, bound any, pageSize, boundBytes int, fields, dynamic []string) error {
	lengths := make([]string, 0, len(fields)+len(dynamic))
	for _, col := range fields {
		lengths = append(lengths, fmt.Sprintf("min(coalesce(octet_length(%s), 0), %d)", col, localHermesMaxPageBytes+1))
	}
	for _, col := range dynamic {
		lengths = append(lengths, fmt.Sprintf("CASE WHEN typeof(%s) IN ('text', 'blob') THEN min(octet_length(%s), %d) ELSE 0 END", col, col, localHermesMaxPageBytes+1))
	}
	query := "SELECT coalesce(sum(" + strings.Join(lengths, " + ") + "), 0) FROM (" + pageQuery + ")"
	var used int64
	if err := tx.QueryRowContext(ctx, query, after, bound, pageSize).Scan(&used); err != nil {
		return err
	}
	if used > int64(localHermesMaxPageBytes-boundBytes) {
		return localHermesInvalid("Hermes metadata byte limit exceeded")
	}
	return nil
}

func localHermesHasMore(ctx context.Context, tx *sql.Tx, query string, after, bound any) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, query, after, bound).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// LocalHermesRow contains only message identity and timing metadata. A message
// UID may identify compression copies; it is not a replacement for the native ID.
type LocalHermesRow struct {
	ID         int64
	SessionID  string
	Role       string
	Timestamp  time.Time
	MessageUID string
}

// LocalHermesSessionRow contains nullable cumulative counters. Valid zero is
// distinct from an absent column or SQL NULL. Counters are not turn deltas.
type LocalHermesSessionRow struct {
	ID               string
	StartedAt        sql.NullFloat64
	EndedAt          sql.NullFloat64
	LastActivityAt   sql.NullFloat64
	InputTokens      sql.NullInt64
	CacheWriteTokens sql.NullInt64
	CacheReadTokens  sql.NullInt64
	OutputTokens     sql.NullInt64
	ReasoningTokens  sql.NullInt64
	// Transient context is populated by the date-range reader only.
	Title           sql.NullString `json:"-"`
	CWD             sql.NullString `json:"-"`
	GitRepoRoot     sql.NullString `json:"-"`
	GitBranch       sql.NullString `json:"-"`
	CreatedSource   sql.NullString `json:"-"`
	ParentSessionID sql.NullString `json:"-"`
}

func localHermesPageLimit(limit int) (int, error) {
	if limit < 1 {
		return 0, fmt.Errorf("Hermes page limit must be positive")
	}
	if limit > localHermesMaxPageSize {
		return localHermesMaxPageSize, nil
	}
	return limit, nil
}

func localHermesColumns(ctx context.Context, tx *sql.Tx, table string) (map[string]bool, error) {
	// Only constant table names supplied by these readers are accepted.
	if table != "messages" && table != "sessions" {
		return nil, fmt.Errorf("unknown Hermes table")
	}
	pragma := "pragma_table_info('" + table + "')"
	var count, bytes, invalid int64
	preflight := fmt.Sprintf("SELECT count(*), coalesce(sum(min(coalesce(octet_length(name), %d), %d)), 0), coalesce(sum(CASE WHEN name IS NULL OR typeof(name) != 'text' OR octet_length(name) > %d THEN 1 ELSE 0 END), 0) FROM %s", localHermesMaxSchemaBytes+1, localHermesMaxSchemaBytes+1, localHermesMaxFieldBytes, pragma)
	if err := tx.QueryRowContext(ctx, preflight).Scan(&count, &bytes, &invalid); err != nil {
		return nil, err
	}
	if count == 0 || count > localHermesMaxSchemaColumns || bytes > localHermesMaxSchemaBytes || invalid != 0 {
		return nil, localHermesInvalid("invalid or oversized Hermes schema")
	}
	projection := fmt.Sprintf("CASE WHEN typeof(name) = 'text' AND octet_length(name) <= %d THEN name ELSE NULL END", localHermesMaxFieldBytes)
	rows, err := tx.QueryContext(ctx, "SELECT "+projection+" FROM "+pragma)
	if err != nil {
		return nil, err
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var name sql.NullString
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if !name.Valid || name.String == "" {
			_ = rows.Close()
			return nil, localHermesInvalid("invalid Hermes schema column")
		}
		columns[name.String] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	required := []string{"id"}
	if table == "messages" {
		required = append(required, "session_id", "role", "timestamp")
	}
	for _, column := range required {
		if !columns[column] {
			return nil, localHermesInvalid("missing Hermes %s metadata column: %s", table, column)
		}
	}
	return columns, nil
}

func localHermesPageError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// ReadLocalHermesMessagePage reads at most limit message headers in numeric-ID
// order, never content or tool arguments. Pass upperBound=0 only on the first
// page, then carry the returned bound until complete. Every page has its own
// read transaction; a new sweep from (0,0) discovers older rows changed by a
// writer as well as appends. The bound limits IDs, not updates: updates between
// pages can be observed in either sweep. The caller must track source identity
// independently: replacing a state.db may reuse IDs, which this cursor cannot
// detect. Each projected text field is limited to 64 KiB and each page to
// 4 MiB of text metadata; exceeding either fails the whole page without
// advancing the input cursor. On any error rows are nil, complete is false,
// and the input cursor is unchanged; do not commit a page checkpoint on error.
func ReadLocalHermesMessagePage(ctx context.Context, path string, afterID, upperBound int64, limit int) ([]LocalHermesRow, int64, int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, afterID, upperBound, false, err
	}
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return nil, afterID, upperBound, false, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, afterID, upperBound, false, err
	}
	defer tx.Rollback()
	rows, next, bound, done, err := localHermesMessagePageTx(ctx, tx, afterID, upperBound, limit)
	if err != nil {
		return nil, afterID, upperBound, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, afterID, upperBound, false, err
	}
	return rows, next, bound, done, nil
}

func localHermesMessagePageTx(ctx context.Context, tx *sql.Tx, afterID, upperBound int64, limit int) ([]LocalHermesRow, int64, int64, bool, error) {
	return localHermesMessagePageTxChecked(ctx, tx, afterID, upperBound, limit, false)
}

// A pinned snapshot can skip this per-page check only after validating every
// message ID in the same transaction. Standalone pages always validate again,
// including continuation pages, because writers may add excluded IDs.
func localHermesValidateMessageIDs(ctx context.Context, tx *sql.Tx) error {
	var invalidID int
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM messages WHERE id IS NULL OR typeof(id) != 'integer' OR id <= 0)").Scan(&invalidID); err != nil {
		return localHermesPageError(ctx, err)
	}
	if invalidID != 0 {
		return localHermesInvalid("invalid Hermes message ID")
	}
	return nil
}

func localHermesMessagePageTxChecked(ctx context.Context, tx *sql.Tx, afterID, upperBound int64, limit int, idsChecked bool) ([]LocalHermesRow, int64, int64, bool, error) {
	fail := func(err error) ([]LocalHermesRow, int64, int64, bool, error) {
		return nil, afterID, upperBound, false, localHermesPageError(ctx, err)
	}
	pageSize, err := localHermesPageLimit(limit)
	if err != nil {
		return fail(err)
	}
	if afterID < 0 || upperBound < 0 || (upperBound == 0 && afterID != 0) || (upperBound > 0 && afterID > upperBound) {
		return fail(fmt.Errorf("invalid Hermes message cursor"))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	columns, err := localHermesColumns(ctx, tx, "messages")
	if err != nil {
		return fail(err)
	}
	if !idsChecked {
		if err := localHermesValidateMessageIDs(ctx, tx); err != nil {
			return fail(err)
		}
	}
	for _, required := range []string{"id", "session_id", "role", "timestamp"} {
		if !columns[required] {
			return fail(localHermesInvalid("missing Hermes message metadata column: %s", required))
		}
	}
	bound := upperBound
	if bound == 0 {
		var max sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT MAX(id) FROM messages").Scan(&max); err != nil {
			return fail(err)
		}
		if !max.Valid {
			return nil, afterID, 0, true, nil
		}
		if max.Int64 <= 0 {
			return fail(localHermesInvalid("invalid Hermes message ID bound"))
		}
		bound = max.Int64
	}
	uid, uidTooLarge := "NULL", "0"
	if columns["message_uid"] {
		uid = localHermesBoundedText("message_uid")
		uidTooLarge = fmt.Sprintf("CASE WHEN octet_length(message_uid) > %d THEN 1 ELSE 0 END", localHermesMaxFieldBytes)
	}
	pageQuery := "SELECT session_id, role, timestamp"
	fields := []string{"session_id", "role"}
	if columns["message_uid"] {
		pageQuery += ", message_uid"
		fields = append(fields, "message_uid")
	}
	pageQuery += " FROM messages WHERE id > ? AND id <= ? ORDER BY id LIMIT ?"
	if err := localHermesPreflightBytes(ctx, tx, pageQuery, afterID, bound, pageSize, 0, fields, []string{"timestamp"}); err != nil {
		return fail(err)
	}
	timestamp := fmt.Sprintf("CASE WHEN octet_length(timestamp) <= %d THEN timestamp ELSE 0 END", localHermesMaxFieldBytes)
	query := "SELECT id, " + localHermesBoundedText("session_id") + ", " + localHermesBoundedText("role") + ", " + timestamp + ", " + uid + ", " + uidTooLarge + " FROM messages WHERE id > ? AND id <= ? ORDER BY id LIMIT ?"
	result, err := tx.QueryContext(ctx, query, afterID, bound, pageSize)
	if err != nil {
		return fail(err)
	}
	out := make([]LocalHermesRow, 0, pageSize)
	usedBytes := 0
	for result.Next() {
		var row LocalHermesRow
		var timestamp sql.NullFloat64
		var uid sql.NullString
		var oversizedUID int
		if err := result.Scan(&row.ID, &row.SessionID, &row.Role, &timestamp, &uid, &oversizedUID); err != nil {
			_ = result.Close()
			return fail(localHermesInvalid("invalid Hermes message metadata"))
		}
		if row.SessionID == "" || row.Role == "" || !timestamp.Valid || oversizedUID != 0 {
			_ = result.Close()
			return fail(localHermesInvalid("invalid Hermes message metadata"))
		}
		row.Timestamp, err = localHermesPageTime(timestamp.Float64)
		if err != nil {
			_ = result.Close()
			return fail(err)
		}
		row.MessageUID = uid.String
		if err := localHermesPageBytes(&usedBytes, row.SessionID, row.Role, row.MessageUID); err != nil {
			_ = result.Close()
			return fail(err)
		}
		out = append(out, row)
	}
	if err := result.Err(); err != nil {
		_ = result.Close()
		return fail(err)
	}
	if err := result.Close(); err != nil {
		return fail(err)
	}
	next := afterID
	if len(out) != 0 {
		next = out[len(out)-1].ID
	}
	hasMore, err := localHermesHasMore(ctx, tx, "SELECT 1 FROM messages WHERE id > ? AND id <= ? LIMIT 1", next, bound)
	if err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return out, next, bound, !hasMore, nil
}

func localHermesPageTime(seconds float64) (time.Time, error) {
	if seconds <= 0 || seconds > 253402300799 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return time.Time{}, localHermesInvalid("invalid Hermes timestamp")
	}
	whole, fraction := math.Modf(seconds)
	return time.Unix(int64(whole), int64(fraction*1e9)).UTC(), nil
}

// ReadLocalHermesSessionPage pages session IDs in binary lexical order. The
// bound is chosen on the first call (empty upperBound); repeat from empty
// cursors after completion to see late updates to existing session counters.
// A database replaced at the same path needs separate source-identity checks.
func ReadLocalHermesSessionPage(ctx context.Context, path, afterID, upperBound string, limit int) ([]LocalHermesSessionRow, string, string, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, afterID, upperBound, false, err
	}
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return nil, afterID, upperBound, false, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, afterID, upperBound, false, err
	}
	defer tx.Rollback()
	rows, next, bound, done, err := localHermesSessionPageTx(ctx, tx, afterID, upperBound, limit)
	if err != nil {
		return nil, afterID, upperBound, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, afterID, upperBound, false, err
	}
	return rows, next, bound, done, nil
}

func localHermesSessionPageTx(ctx context.Context, tx *sql.Tx, afterID, upperBound string, limit int) ([]LocalHermesSessionRow, string, string, bool, error) {
	return localHermesSessionPageTxChecked(ctx, tx, afterID, upperBound, limit, false)
}

// A pinned snapshot may skip per-page validation only after checking every
// session ID within that same transaction. Independent pages always recheck.
func localHermesValidateSessionIDs(ctx context.Context, tx *sql.Tx) error {
	var invalidID int
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sessions WHERE id IS NULL OR typeof(id) != 'text' OR id = '' COLLATE BINARY)").Scan(&invalidID); err != nil {
		return localHermesPageError(ctx, err)
	}
	if invalidID != 0 {
		return localHermesInvalid("invalid Hermes session ID")
	}
	return nil
}

func localHermesSessionPageTxChecked(ctx context.Context, tx *sql.Tx, afterID, upperBound string, limit int, idsChecked bool) ([]LocalHermesSessionRow, string, string, bool, error) {
	fail := func(err error) ([]LocalHermesSessionRow, string, string, bool, error) {
		return nil, afterID, upperBound, false, localHermesPageError(ctx, err)
	}
	pageSize, err := localHermesPageLimit(limit)
	if err != nil {
		return fail(err)
	}
	if (upperBound == "" && afterID != "") || (upperBound != "" && strings.Compare(afterID, upperBound) > 0) {
		return fail(fmt.Errorf("invalid Hermes session cursor"))
	}
	if len(afterID) > localHermesMaxFieldBytes || len(upperBound) > localHermesMaxFieldBytes {
		return fail(fmt.Errorf("Hermes metadata byte limit exceeded"))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	columns, err := localHermesColumns(ctx, tx, "sessions")
	if err != nil {
		return fail(err)
	}
	if !idsChecked {
		if err := localHermesValidateSessionIDs(ctx, tx); err != nil {
			return fail(err)
		}
	}
	if !columns["id"] {
		return fail(localHermesInvalid("missing Hermes session ID column"))
	}
	bound := upperBound
	if bound == "" {
		var max sql.NullString
		err := tx.QueryRowContext(ctx, "SELECT "+localHermesBoundedText("id")+" FROM sessions ORDER BY id COLLATE BINARY DESC LIMIT 1").Scan(&max)
		if err == sql.ErrNoRows {
			return nil, afterID, "", true, nil
		}
		if err != nil {
			return fail(err)
		}
		if !max.Valid || max.String == "" {
			return fail(localHermesInvalid("invalid Hermes session ID bound"))
		}
		bound = max.String
	}
	optional := []string{"started_at", "ended_at", "last_activity_at", "input_tokens", "cache_write_tokens", "cache_read_tokens", "output_tokens", "reasoning_tokens"}
	projection := []string{localHermesBoundedText("id")}
	pageDynamic := []string{}
	for _, col := range optional {
		if columns[col] {
			pageDynamic = append(pageDynamic, col)
			invalid := "-1"
			if col == "started_at" || col == "ended_at" || col == "last_activity_at" {
				invalid = "0"
			}
			projection = append(projection, fmt.Sprintf("CASE WHEN %s IS NULL OR octet_length(%s) <= %d THEN %s ELSE %s END", col, col, localHermesMaxFieldBytes, col, invalid))
		} else {
			projection = append(projection, "NULL")
		}
	}
	pageQuery := "SELECT " + strings.Join(append([]string{"id"}, pageDynamic...), ", ") + " FROM sessions WHERE id COLLATE BINARY > ? AND id COLLATE BINARY <= ? ORDER BY id COLLATE BINARY LIMIT ?"
	if err := localHermesPreflightBytes(ctx, tx, pageQuery, afterID, bound, pageSize, len(bound), []string{"id"}, pageDynamic); err != nil {
		return fail(err)
	}
	query := "SELECT " + strings.Join(projection, ", ") + " FROM sessions WHERE id COLLATE BINARY > ? AND id COLLATE BINARY <= ? ORDER BY id COLLATE BINARY LIMIT ?"
	result, err := tx.QueryContext(ctx, query, afterID, bound, pageSize)
	if err != nil {
		return fail(err)
	}
	out := make([]LocalHermesSessionRow, 0, pageSize)
	usedBytes := len(bound)
	for result.Next() {
		var row LocalHermesSessionRow
		if err := result.Scan(&row.ID, &row.StartedAt, &row.EndedAt, &row.LastActivityAt,
			&row.InputTokens, &row.CacheWriteTokens, &row.CacheReadTokens, &row.OutputTokens, &row.ReasoningTokens); err != nil {
			_ = result.Close()
			return fail(localHermesInvalid("invalid Hermes session metadata"))
		}
		if row.ID == "" {
			_ = result.Close()
			return fail(localHermesInvalid("invalid Hermes session ID"))
		}
		if err := localHermesPageBytes(&usedBytes, row.ID); err != nil {
			_ = result.Close()
			return fail(err)
		}
		for _, value := range []sql.NullFloat64{row.StartedAt, row.EndedAt, row.LastActivityAt} {
			if value.Valid {
				if _, err := localHermesPageTime(value.Float64); err != nil {
					_ = result.Close()
					return fail(err)
				}
			}
		}
		for _, value := range []sql.NullInt64{row.InputTokens, row.CacheWriteTokens, row.CacheReadTokens, row.OutputTokens, row.ReasoningTokens} {
			if value.Valid && value.Int64 < 0 {
				_ = result.Close()
				return fail(localHermesInvalid("invalid Hermes session usage counter"))
			}
		}
		out = append(out, row)
	}
	if err := result.Err(); err != nil {
		_ = result.Close()
		return fail(err)
	}
	if err := result.Close(); err != nil {
		return fail(err)
	}
	next := afterID
	if len(out) != 0 {
		next = out[len(out)-1].ID
	}
	hasMore, err := localHermesHasMore(ctx, tx, "SELECT 1 FROM sessions WHERE id COLLATE BINARY > ? AND id COLLATE BINARY <= ? LIMIT 1", next, bound)
	if err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return out, next, bound, !hasMore, nil
}
