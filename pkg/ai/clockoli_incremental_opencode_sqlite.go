//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"modernc.org/sqlite"
)

// This is a full replacement snapshot, not an incremental cursor. The caller
// must publish it only after a nil error, replacing prior rows for this source.
// Offsets are deterministic positive ordinals in the filtered snapshot, not
// SQLite byte positions or native IDs; they can shift as rows change and must
// never be treated as incremental cursors.
// No transcript, part, title, directory or path column is projected into Go.
const (
	openCodeMetadataRowBudget   = 1024 * 1024
	openCodeMetadataTotalBudget = 64 * 1024 * 1024
	openCodeMetadataCountBudget = 50000
)

type openCodeSQLiteObservation struct {
	record LocalActivityRecord
	seq    int64
}

// ReadLocalOpenCodeSQLite reads known OpenCode SQLite layouts from one pinned
// read-only transaction. Errors discard the entire candidate snapshot. Cursor
// carries only validated physical main-file identity and size for source
// reconciliation, not an incremental checkpoint or a database content hash.
func ReadLocalOpenCodeSQLite(ctx context.Context, source LocalActivitySource) (LocalActivityRead, error) {
	return readLocalOpenCodeSQLite(ctx, source, nil)
}

func readLocalOpenCodeSQLite(ctx context.Context, source LocalActivitySource, afterSchema func()) (LocalActivityRead, error) {
	return readLocalOpenCodeSQLiteWithHooks(ctx, source, afterSchema, nil)
}

func readLocalOpenCodeSQLiteWithHooks(ctx context.Context, source LocalActivitySource, afterSchema, afterRead func()) (LocalActivityRead, error) {
	return readLocalOpenCodeSQLiteWithOpeningHooks(ctx, source, nil, nil, afterSchema, afterRead)
}

func readLocalOpenCodeSQLiteWithOpeningHooks(ctx context.Context, source LocalActivitySource, beforeSQLiteOpen, afterSQLiteOpen, afterSchema, afterRead func()) (LocalActivityRead, error) {
	read, _, err := readLocalOpenCodeSQLiteSnapshot(ctx, source, false, beforeSQLiteOpen, afterSQLiteOpen, afterSchema, afterRead)
	return read, err
}

// OpenCodeDirectUserKey binds the native message and session IDs to the
// collector's deterministic full-snapshot ordinal. It is not a turn identity.
type OpenCodeDirectUserKey struct {
	SessionID string
	MessageID string
	Ordinal   int64
}

// OpenCodeDirectUserRead is transient and must never be persisted or serialized.
// Its cursor is the same source cursor as the metadata snapshot.
type OpenCodeDirectUserRead struct {
	Started map[string]int64                 `json:"-"`
	Read    LocalActivityRead                `json:"-"`
	Text    map[OpenCodeDirectUserKey]string `json:"-"`
}

// ReadLocalOpenCodeSQLiteDirectUserText opts into bounded text only for native
// user messages and their text parts. It reuses the validated pinned metadata
// transaction; failure discards both the metadata and text candidates.
func ReadLocalOpenCodeSQLiteDirectUserText(ctx context.Context, source LocalActivitySource) (OpenCodeDirectUserRead, error) {
	read, text, err := readLocalOpenCodeSQLiteSnapshot(ctx, source, true, nil, nil, nil, nil)
	if err != nil {
		return OpenCodeDirectUserRead{}, err
	}
	return OpenCodeDirectUserRead{Read: read, Text: text}, nil
}

// A bounded pass keeps a single read transaction and only materializes
// message metadata pages. Matching opts in to text on direct user rows.
type openCodeWindow struct {
	started    map[string]int64
	start, end time.Time
	visit      func([]LocalActivityRecord) error
}

func ReadLocalOpenCodeWindow(ctx context.Context, source LocalActivitySource, start, end time.Time, withText bool, visit func([]LocalActivityRecord) error) (OpenCodeDirectUserRead, error) {
	if start.IsZero() || !start.Before(end) || (withText && visit != nil) {
		return OpenCodeDirectUserRead{}, errors.New("invalid OpenCode window")
	}
	w := &openCodeWindow{start: start, end: end, visit: visit, started: map[string]int64{}}
	read, text, e := readLocalOpenCodeSQLiteSnapshot(ctx, source, withText, nil, nil, nil, nil, w)
	if e != nil {
		return OpenCodeDirectUserRead{}, e
	}
	return OpenCodeDirectUserRead{Read: read, Text: text, Started: w.started}, nil
}

func readLocalOpenCodeSQLiteSnapshot(ctx context.Context, source LocalActivitySource, withText bool, beforeSQLiteOpen, afterSQLiteOpen, afterSchema, afterRead func(), windows ...*openCodeWindow) (LocalActivityRead, map[OpenCodeDirectUserKey]string, error) {
	var window *openCodeWindow
	if len(windows) != 0 {
		window = windows[0]
	}
	fail := func() (LocalActivityRead, map[OpenCodeDirectUserKey]string, error) {
		return LocalActivityRead{}, nil, errors.New("OpenCode SQLite metadata reconciliation failed")
	}
	if source.Harness != "opencode" || source.Type != "sqlite" || source.Path == "" || ctx.Err() != nil {
		return fail()
	}
	// Keep a handle to the exact main database file before SQLite resolves its
	// pathname. WAL pages belong to the pinned transaction; only main-file
	// identity, size and mtime are stability metadata, never a content hash.
	fh, err := openClockoliSource(source.Path)
	if err != nil {
		return fail()
	}
	defer fh.Close() //nolint:errcheck
	initial, err := fh.Stat()
	if err != nil || !initial.Mode().IsRegular() {
		return fail()
	}
	atPath, err := os.Stat(source.Path)
	if err != nil || !os.SameFile(initial, atPath) || window == nil && (initial.Size() != atPath.Size() || !initial.ModTime().Equal(atPath.ModTime())) {
		return fail()
	}
	identity, err := clockoliJSONLFileID(fh, initial)
	if err != nil || identity == "" {
		return fail()
	}
	digest := sha256.Sum256([]byte(identity))
	if beforeSQLiteOpen != nil {
		beforeSQLiteOpen() // test-only replacement in the SQLite opening window
	}
	db, err := openAISQLiteDB(ctx, source.Path)
	if err != nil {
		return fail()
	}
	defer db.Close() //nolint:errcheck
	// openAISQLiteDB establishes and configures the only pooled connection.
	// Keep it pinned from file-control validation through the WAL snapshot;
	// db.BeginTx could otherwise acquire a different physical main file.
	conn, err := db.Conn(ctx)
	if err != nil {
		return fail()
	}
	defer conn.Close() //nolint:errcheck
	if afterSQLiteOpen != nil {
		afterSQLiteOpen() // test-only restoration after the SQLite connection opens
	}
	if err := conn.Raw(func(driverConn any) error {
		return openCodeSQLiteOpenedMainFileMatches(driverConn, identity)
	}); err != nil {
		return fail()
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fail()
	}
	defer tx.Rollback() //nolint:errcheck
	tables := map[string]bool{}
	// Enumerate the pinned schema, not only known names: a future message
	// generation must not be mistaken for a complete legacy snapshot.
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN typeof(name)='text' AND octet_length(name)<=256 THEN name END FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return fail()
	}
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil || name == "" {
			_ = rows.Close()
			return fail()
		}
		switch name {
		case "session", "session_v2", "message", "session_message", "part":
			tables[name] = true
		default:
			// Conservative name heuristic; arbitrary future renames cannot be
			// identified without a documented OpenCode schema contract.
			if strings.HasPrefix(name, "message_") || strings.HasPrefix(name, "session_message_") {
				_ = rows.Close()
				return fail()
			}
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return fail()
	}
	if afterSchema != nil {
		afterSchema() // test-only WAL commit while the read snapshot is pinned
	}
	v1 := tables["message"] && tables["session"]
	v2 := tables["session_message"] && (tables["session_v2"] || tables["session"])
	if !v1 && !v2 || tables["message"] && !v1 || tables["session_message"] && !v2 || tables["session_v2"] && !tables["session_message"] {
		return fail()
	}
	if tables["session"] && !v1 && !v2 {
		return fail()
	}
	schemaCount, schemaBytes := 0, 0
	for table, cols := range map[string][]string{"session": {"id"}, "session_v2": {"id"}, "message": {"id", "session_id", "time_created", "data"}, "session_message": {"id", "session_id", "type", "seq", "time_created", "data"}, "part": {"id", "message_id", "session_id", "data", "time_created"}} {
		if !tables[table] || (table == "part" && !withText) {
			continue
		}
		present := map[string]bool{}
		// Project only a bounded name: types and defaults may contain arbitrarily
		// large schema text and must never be materialized in Go.
		schema, queryErr := tx.QueryContext(ctx, `SELECT CASE WHEN typeof(name)='text' AND octet_length(name)<=256 THEN name END FROM pragma_table_info(?)`, table)
		if queryErr != nil {
			return fail()
		}
		for schema.Next() {
			var name sql.NullString
			if schema.Scan(&name) != nil || !name.Valid || !openCodeMetadataID(name.String) {
				_ = schema.Close()
				return fail()
			}
			schemaCount++
			schemaBytes += len(name.String)
			if schemaCount > openCodeMetadataCountBudget || schemaBytes > openCodeMetadataTotalBudget {
				_ = schema.Close()
				return fail()
			}
			present[name.String] = true
		}
		queryErr = schema.Err()
		_ = schema.Close()
		if queryErr != nil {
			return fail()
		}
		for _, col := range cols {
			if !present[col] {
				return fail()
			}
		}
	}
	// The session tables are read independently. A v2 message must belong to the
	// selected v2 table; legacy-only messages belong to the legacy session table.
	sessions := map[string]map[string]bool{}
	count := 0
	total := int64(0)
	for _, table := range []string{"session", "session_v2"} {
		if !tables[table] {
			continue
		}
		if window != nil {
			continue
		} // scoped session ownership is verified in the range query
		ids := map[string]bool{}
		rows, err = tx.QueryContext(ctx, `SELECT CASE WHEN typeof(id)='text' AND octet_length(id)<=256 THEN id END FROM "`+table+`"`)
		if err != nil {
			return fail()
		}
		for rows.Next() {
			var id sql.NullString
			if rows.Scan(&id) != nil || !id.Valid || !openCodeMetadataID(id.String) {
				_ = rows.Close()
				return fail()
			}
			if ids[id.String] {
				_ = rows.Close()
				return fail()
			}
			ids[id.String] = true
			count++
			total += int64(len(id.String))
			if count > openCodeMetadataCountBudget || total > openCodeMetadataTotalBudget {
				_ = rows.Close()
				return fail()
			}
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return fail()
		}
		sessions[table] = ids
	}
	observations := make([]openCodeSQLiteObservation, 0)
	owned := map[string]bool{}
	var ordinal int64
	var page []LocalActivityRecord
	var collected []LocalActivityRecord
	flush := func() error {
		if len(page) == 0 {
			return nil
		}
		if window.visit != nil {
			if e := window.visit(page); e != nil {
				return e
			}
		} else {
			collected = append(collected, page...)
		}
		page = nil
		count, total = 0, 0
		return nil
	}
	for _, table := range []string{"session_message", "message"} {
		seenMessages := map[string]bool{}
		if !tables[table] {
			continue
		}
		sessionTable := "session"
		if table == "session_message" && tables["session_v2"] {
			sessionTable = "session_v2"
		}
		// CASE guards every JSON projection; oversized or malformed data yields NULL
		// metadata and fails the entire read rather than silently dropping a row.
		guard := `typeof(data)='text' AND octet_length(data)<=? AND json_valid(data) AND json_type(data)='object' AND
   (json_type(data,'$.tokens') IS NULL OR json_type(data,'$.tokens') IN ('object','null')) AND
   (json_type(data,'$.tokens.cache') IS NULL OR json_type(data,'$.tokens.cache') IN ('object','null'))`
		query := `SELECT CASE WHEN typeof(id)='text' AND octet_length(id)<=256 THEN id END,
   CASE WHEN typeof(session_id)='text' AND octet_length(session_id)<=256 THEN session_id END,
	   CASE WHEN typeof(time_created)='integer' THEN time_created END, octet_length(data),`
		if table == "session_message" {
			query += `CASE WHEN typeof(type)='text' AND octet_length(type)<=32 THEN type END, CASE WHEN typeof(seq)='integer' THEN seq END,`
		} else {
			query += `CASE WHEN ` + guard + ` AND json_extract(data,'$.role') IN ('user','assistant') THEN json_extract(data,'$.role') END, -1,`
		}
		paths := []string{"$.tokens.input", "$.tokens.cache.read", "$.tokens.cache.write", "$.tokens.output", "$.tokens.reasoning"}
		for i, p := range paths {
			if i > 0 {
				query += ","
			}
			query += `CASE WHEN ` + guard + ` THEN CASE WHEN json_type(data,'` + p + `')='integer' THEN json_extract(data,'` + p + `') WHEN json_type(data,'` + p + `') IS NULL OR json_type(data,'` + p + `')='null' THEN NULL ELSE -1 END END`
		}
		query += `, CASE WHEN ` + guard + ` THEN 1 ELSE 0 END,
   CASE WHEN ` + guard + ` THEN CASE WHEN json_type(data,'$.parentID')='text' AND octet_length(json_extract(data,'$.parentID')) BETWEEN 1 AND 256
   THEN json_extract(data,'$.parentID') END END,
    CASE WHEN ` + guard + ` THEN CASE WHEN json_type(data,'$.model.modelID')='text' AND octet_length(json_extract(data,'$.model.modelID'))<=128 THEN json_extract(data,'$.model.modelID')
         WHEN json_type(data,'$.modelID')='text' AND octet_length(json_extract(data,'$.modelID'))<=128 THEN json_extract(data,'$.modelID') END END,
    CASE WHEN ` + guard + ` THEN CASE WHEN json_extract(data,'$.finish')='stop' AND json_type(data,'$.time.completed')='integer' AND json_extract(data,'$.time.completed') BETWEEN time_created AND 253402300799999 THEN json_extract(data,'$.time.completed') END END,
    CASE WHEN ` + guard + ` THEN CASE WHEN json_type(data,'$.tokens.total')='integer' AND json_extract(data,'$.tokens.total')>=0 THEN json_extract(data,'$.tokens.total') END END FROM "` + table + `"`
		args := make([]any, 0, 8)
		n := 10
		if table == "message" {
			n = 11
		}
		for i := 0; i < n; i++ {
			args = append(args, openCodeMetadataRowBudget)
		}
		if window != nil {
			// Only scalar metadata crosses the SQLite boundary. Native v2
			// owns a session even when its v2 rows precede this interval.
			query = strings.Replace(query, "THEN session_id END", "AND EXISTS (SELECT 1 FROM "+sessionTable+" s WHERE s.id="+table+".session_id) THEN session_id END", 1)
			query += " WHERE time_created>=? AND time_created<?"
			args = append(args, window.start.UnixMilli(), window.end.UnixMilli())
			if table == "message" && v2 {
				query += " AND NOT EXISTS (SELECT 1 FROM session_message newer WHERE newer.session_id=message.session_id)"
			}
			if table == "session_message" {
				query += " AND type NOT IN ('tool','tool_result','compaction')"
			}
			query += " ORDER BY time_created,session_id,"
			if table == "session_message" {
				query += "seq,"
			}
			query += "id"
		}
		rows, err = tx.QueryContext(ctx, query, args...)
		if err != nil {
			return fail()
		}
		for rows.Next() {
			var id, sid, role, parent, model sql.NullString
			var completed, nativeTotal sql.NullInt64
			var created, seq sql.NullInt64
			var size sql.NullInt64
			var valid sql.NullInt64
			var counters [5]any
			if rows.Scan(&id, &sid, &created, &size, &role, &seq, &counters[0], &counters[1], &counters[2], &counters[3], &counters[4], &valid, &parent, &model, &completed, &nativeTotal) != nil || !id.Valid || !sid.Valid || !openCodeMetadataID(id.String) || !openCodeMetadataID(sid.String) || !created.Valid || created.Int64 <= 0 || time.UnixMilli(created.Int64).Year() > 9999 || !size.Valid || size.Int64 < 0 || size.Int64 > openCodeMetadataRowBudget || !valid.Valid || valid.Int64 != 1 || !role.Valid || !seq.Valid {
				_ = rows.Close()
				return fail()
			}
			if window == nil && !sessions[sessionTable][sid.String] || seenMessages[id.String] {
				_ = rows.Close()
				return fail()
			}
			seenMessages[id.String] = true
			if table == "session_message" {
				if seq.Int64 < 0 {
					_ = rows.Close()
					return fail()
				}
				owned[sid.String] = true
			}
			if role.String != "assistant" && role.String != "user" && !(table == "session_message" && role.String == "compaction") {
				_ = rows.Close()
				return fail()
			}
			count++
			total += int64(len(id.String)+len(sid.String)+len(role.String)) + size.Int64
			if count > openCodeMetadataCountBudget || total > openCodeMetadataTotalBudget {
				_ = rows.Close()
				return fail()
			}
			usage := &LocalActivityUsage{Semantics: "delta"}
			fields := []**int64{&usage.Input, &usage.CachedInput, &usage.CacheWrite, &usage.Output, &usage.Reasoning}
			hasUsage := false
			for i, v := range counters {
				if v == nil {
					continue
				}
				number, ok := v.(int64)
				if !ok || number < 0 {
					_ = rows.Close()
					return fail()
				}
				copy := number
				*fields[i] = &copy
				hasUsage = true
			}
			if role.String == "compaction" {
				continue
			}
			record := LocalActivityRecord{SessionID: sid.String, NativeKey: id.String, Kind: "message", Role: role.String, Timestamp: time.UnixMilli(created.Int64)}
			if role.String == "user" {
				record.Model = model.String
			}

			if role.String == "assistant" {
				record.TurnID = parent.String
				record.CompletedMS = completed.Int64
				record.Model = model.String
				if nativeTotal.Valid {
					record.NativeTotal = &nativeTotal.Int64
				}
			}
			if role.String == "assistant" && hasUsage {
				record.Usage = usage
			}
			if window != nil {
				// Preserve native session origin as a scalar for the index.
				// Never fetch pre-window parts or their message content.
				if withText && record.Role == "user" && window.started[record.SessionID] == 0 {
					var first sql.NullInt64
					if err := tx.QueryRowContext(ctx, "SELECT min(time_created) FROM "+table+" WHERE session_id=? AND time_created>0 AND time_created<=?", record.SessionID, created.Int64).Scan(&first); err != nil || !first.Valid {
						_ = rows.Close()
						return fail()
					}
					window.started[record.SessionID] = first.Int64
				}
				ordinal++
				record.Offset = ordinal
				page = append(page, record)
				if len(page) == 200 {
					if e := flush(); e != nil {
						_ = rows.Close()
						return LocalActivityRead{}, nil, e
					}
				}
				continue
			}
			observations = append(observations, openCodeSQLiteObservation{record: record, seq: seq.Int64})
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return fail()
		}
	}
	records := make([]LocalActivityRecord, 0, len(observations))
	sort.SliceStable(observations, func(i, j int) bool {
		a, b := observations[i], observations[j]
		if !a.record.Timestamp.Equal(b.record.Timestamp) {
			return a.record.Timestamp.Before(b.record.Timestamp)
		}
		if a.record.SessionID != b.record.SessionID {
			return a.record.SessionID < b.record.SessionID
		}
		if a.seq != b.seq {
			return a.seq < b.seq
		}
		return a.record.NativeKey < b.record.NativeKey
	})
	for _, o := range observations {
		if o.seq < 0 && owned[o.record.SessionID] {
			continue
		}
		// This is an ordinal within the filtered replacement snapshot, not a
		// byte offset or incremental cursor. Reassign on every full replacement.
		o.record.Offset = int64(len(records) + 1)
		records = append(records, o.record)
	}
	if window != nil {
		if e := flush(); e != nil {
			return LocalActivityRead{}, nil, e
		}
		records = collected
	}
	var text map[OpenCodeDirectUserKey]string
	if withText {
		var textErr error
		text, textErr = openCodeDirectTextInSnapshot(ctx, tx, tables["part"], records, window != nil)
		if textErr != nil {
			return fail()
		}
	}
	if ctx.Err() != nil {
		return fail()
	}
	if tx.Commit() != nil {
		return fail()
	}
	// Release SQLite's own non-share-delete handle before the final
	// identity check. The independent physical handle remains pinned.
	if conn.Close() != nil || db.Close() != nil {
		return fail()
	}
	if afterRead != nil {
		afterRead() // test-only replacement after row traversal
	}
	end, statErr := fh.Stat()
	atPath, pathErr := os.Stat(source.Path)
	if ctx.Err() != nil || statErr != nil || pathErr != nil || !os.SameFile(initial, end) || !os.SameFile(end, atPath) ||
		window == nil && (end.Size() != initial.Size() || !end.ModTime().Equal(initial.ModTime()) ||
			atPath.Size() != initial.Size() || !atPath.ModTime().Equal(initial.ModTime())) {
		return fail()
	}
	size := initial.Size()
	if window != nil {
		size = ordinal
	}
	return LocalActivityRead{Records: records, Reset: true, Cursor: ClockoliJSONLCursor{
		SourceID: hex.EncodeToString(digest[:]), SourceSize: size,
	}}, text, nil
}

func openCodeSQLiteOpenedMainFileMatches(driverConn any, heldIdentity string) error {
	control, ok := driverConn.(sqlite.OpenedMainFileIdentity)
	if !ok || heldIdentity == "" {
		return errors.New("SQLite main file identity unavailable")
	}
	opened, err := control.FileControlMainFileIdentity()
	if err != nil || fmt.Sprintf("%d:%d", opened.Device, opened.File) != heldIdentity {
		return errors.New("SQLite main file identity mismatch or unsupported")
	}
	return nil
}

func openCodeMetadataID(s string) bool { return s != "" && len(s) <= 256 && !containsControl(s) }
func containsControl(s string) bool {
	for _, r := range s {
		if r < 32 || r == 127 {
			return true
		}
	}
	return false
}
