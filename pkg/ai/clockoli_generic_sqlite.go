//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
)

// Use the plugin's discovery, projections and decoder, without creating or
// advancing WakaTime cursors. Rows are streamed under the upstream read limits.
func (s *clockoliGenericScan) sqlite(ctx context.Context, p genericAIProvider) error {
	ctx, cancel := aiSQLiteContext(ctx)
	defer cancel()
	paths, err := genericAISQLitePaths(p.parser, p.config, p.sqliteRoots)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		st, e := s.source(p, path, "sqlite")
		if e == nil {
			e = st.database(ctx)
		}
		if errors.Is(e, errGenericVisit) {
			return e
		}
		if e != nil {
			err = errGenericSource
		}
	}
	return err
}

func (st *genericStream) database(ctx context.Context) error {
	db, err := openAISQLiteDB(ctx, st.source.Path)
	if err != nil {
		return err
	}
	defer db.Close()
	// openAISQLiteDB is mode=ro and limits the pool to one connection.
	// Use an explicit snapshot across schema, parent lookups and table reads.
	if _, err = db.ExecContext(ctx, "BEGIN"); err != nil {
		return err
	}
	defer db.ExecContext(context.Background(), "ROLLBACK") //nolint:errcheck
	tables, err := genericAISQLiteTables(ctx, db)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if st.provider.sqliteTables != nil && !slices.Contains(st.provider.sqliteTables, table) {
			continue
		}
		st.table = table
		if e := st.rows(ctx, db); e != nil {
			if errors.Is(e, errGenericVisit) || ctx.Err() != nil {
				return e
			}
			err = errGenericSource
		}
	}
	return err
}

func (st *genericStream) rows(ctx context.Context, db *sql.DB) error {
	table := st.table
	rowID, err := genericAISQLiteRowID(ctx, db, table)
	if err != nil {
		return err
	}
	order, keys, err := genericAISQLiteOrder(ctx, db, table, rowID)
	if err != nil {
		return err
	}
	projection := "*"
	if rowID != "" {
		projection = rowID + ", *"
	}
	query := "SELECT " + projection + " FROM " + aiSQLiteQuote(table)
	var args []any
	if st.provider.sqliteQuery != nil {
		query, args = st.provider.sqliteQuery(table, projection, st.scan.since)
	}
	rows, err := db.QueryContext(ctx, query+" ORDER BY "+order, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	if rowID != "" {
		cols[0] = "\x00rowid"
	}
	for i := 0; rows.Next(); i++ {
		row, err := genericAISQLiteRawRow(ctx, rows, cols)
		if err != nil {
			return err
		}
		position := strconv.Itoa(i)
		if rowID != "" {
			id, ok := row[cols[0]].(int64)
			if !ok {
				return errGenericSource
			}
			position = strconv.FormatInt(id, 10)
			delete(row, cols[0])
		} else if len(keys) > 0 {
			pk := make([]any, len(keys))
			for i, k := range keys {
				pk[i] = row[k]
			}
			encoded, err := json.Marshal(pk)
			if err != nil {
				return err
			}
			position = string(encoded)
		}
		if decode := st.provider.sqliteEvents; decode != nil {
			for j, event := range decode(table, row) {
				if err := st.projected(position, j, event); err != nil {
					return err
				}
			}
			continue
		}
		if err := st.values(ctx, position, genericAISQLiteDecodeRow(row)); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ZCode's own projection already checks the parent role, exclusions and
// synthetic flag and separates message usage from parts and tool telemetry.
func (st *genericStream) projected(position string, part int, n genericAIEvent) error {
	r := LocalActivityRecord{SessionID: n.sessionID, NativeKey: n.recordID, Timestamp: n.timestamp, Model: n.model}
	e := GenericEvent{Position: position, Part: part, Tool: n.toolName, File: n.filePath, CWD: n.cwd, Text: genericTextBlocks(n.prompt)}
	switch {
	case e.Text != "":
		r.Kind = "message"
		r.Role = "user"
	case n.tokensFound:
		r.Kind = "usage"
		r.Usage = &LocalActivityUsage{Semantics: "delta", Input: &n.input, CachedInput: &n.cachedInput, Output: &n.output}
	case n.toolName != "" || n.filePath != "":
		r.Kind = "tool"
	default:
		return nil
	}
	e.Record = r
	return st.emit(e)
}
