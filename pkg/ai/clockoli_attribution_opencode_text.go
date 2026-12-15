//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const openCodeTextPartLimit = 16 * 1024
const openCodeTextMessageLimit = 32 * 1024
const openCodeTextTotalLimit = 8 * 1024 * 1024

// The query never projects part.data or assistant/system/tool text. Its CASE
// guards materialization in SQLite before the text crosses into Go.
const openCodeSelectedPartQuery = `SELECT
 CASE WHEN typeof(id)='text' AND octet_length(id)<=256 THEN id END,
 CASE WHEN typeof(session_id)='text' AND octet_length(session_id)<=256 THEN session_id END,
 octet_length(data),
 CASE WHEN typeof(data)='text' AND octet_length(data)<=? AND json_valid(data) AND json_type(data)='object'
 THEN CASE WHEN json_type(data,'$.type')='text' THEN json_extract(data,'$.type') END END,
 CASE WHEN typeof(data)='text' AND octet_length(data)<=? AND json_valid(data) AND json_type(data)='object'
 THEN CASE WHEN json_type(data,'$.type')='text' AND json_extract(data,'$.type')='text'
 AND json_type(data,'$.text')='text' AND octet_length(json_extract(data,'$.text'))<=?
 THEN json_extract(data,'$.text') END END,
 CASE WHEN typeof(data)='text' AND octet_length(data)<=? AND json_valid(data) AND json_type(data)='object'
 THEN CASE WHEN json_type(data,'$.synthetic')='true' THEN 1 WHEN json_type(data,'$.ignored') IS NULL THEN 0 WHEN json_type(data,'$.ignored') IN ('true','false') THEN json_extract(data,'$.ignored') END END,
 CASE WHEN typeof(data)='text' AND octet_length(data)<=? AND json_valid(data) AND json_type(data)='object'
 THEN CASE WHEN (json_type(data,'$.id') IS NULL OR json_type(data,'$.id')='text')
 AND (json_type(data,'$.messageID') IS NULL OR json_type(data,'$.messageID')='text')
 AND (json_type(data,'$.sessionID') IS NULL OR json_type(data,'$.sessionID')='text')
 AND (json_type(data,'$.id') IS NULL OR json_extract(data,'$.id')=id)
 AND (json_type(data,'$.messageID') IS NULL OR json_extract(data,'$.messageID')=message_id)
 AND (json_type(data,'$.sessionID') IS NULL OR json_extract(data,'$.sessionID')=session_id)
 THEN 1 END END
 FROM part WHERE message_id=? ORDER BY time_created,id`

func openCodeDirectTextInSnapshot(ctx context.Context, tx *sql.Tx, hasParts bool, records []LocalActivityRecord, windowed bool) (map[OpenCodeDirectUserKey]string, error) {
	out := make(map[OpenCodeDirectUserKey]string)
	selected := make(map[string]bool)
	allIDs := make(map[string]bool)
	for _, r := range records {
		if allIDs[r.NativeKey] {
			return nil, errors.New("ambiguous OpenCode native message identity")
		}
		allIDs[r.NativeKey] = true
		if r.Role == "user" {
			selected[r.NativeKey] = true
		}
	}
	if len(selected) == 0 {
		return out, nil
	}
	if !hasParts {
		return nil, errors.New("OpenCode text part schema unavailable")
	}
	seenParts := make(map[string]bool)
	count, total := 0, 0
	textTotal := 0
	selectedQuery := openCodeSelectedPartQuery
	filter := ""
	if windowed {
		// Filter known non-text parts in SQLite, before the payload budget.
		// Unknown or malformed user text still fails closed.
		filter = ` AND CASE WHEN json_valid(data) THEN coalesce(json_extract(data,'$.type'),'') NOT IN ('tool','tool_result','reasoning','file','step-start','step-finish','snapshot','patch','agent','subtask') ELSE 1 END`
		selectedQuery = strings.Replace(selectedQuery, " ORDER BY", filter+" ORDER BY", 1)
	}
	for idx, r := range records {
		if windowed && idx%200 == 0 {
			count, total, textTotal = 0, 0, 0
		}
		if r.Role != "user" {
			continue
		}
		// Preflight the entire selected message before ORDER BY or materializing
		// even bounded scalar projections. A selected oversized part is an error,
		// not a silently missing segment of the user's request.
		var rowsCount, bytesCount, validSortKey sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT count(*),sum(coalesce(octet_length(id),0)+coalesce(octet_length(session_id),0)+coalesce(octet_length(data),0)+coalesce(octet_length(time_created),0)),min(CASE WHEN typeof(time_created)='integer' AND time_created>0 THEN 1 ELSE 0 END) FROM part WHERE message_id=?`+filter, r.NativeKey).Scan(&rowsCount, &bytesCount, &validSortKey); err != nil || !rowsCount.Valid || rowsCount.Int64 > openCodeMetadataCountBudget-int64(count) || bytesCount.Valid && bytesCount.Int64 > openCodeMetadataTotalBudget-int64(total) || rowsCount.Int64 > 0 && (!validSortKey.Valid || validSortKey.Int64 != 1) {
			return nil, errors.New("OpenCode selected part preflight failed")
		}
		rows, err := tx.QueryContext(ctx, selectedQuery, openCodeMetadataRowBudget, openCodeMetadataRowBudget, openCodeTextPartLimit, openCodeMetadataRowBudget, openCodeMetadataRowBudget, r.NativeKey)
		if err != nil {
			return nil, err
		}
		parts := make([]string, 0)
		messageBytes := 0
		for rows.Next() {
			var id, sid, kind, text sql.NullString
			var size, ignored, consistent sql.NullInt64
			if err = rows.Scan(&id, &sid, &size, &kind, &text, &ignored, &consistent); err != nil {
				break
			}
			if !id.Valid || !sid.Valid || !openCodeMetadataID(id.String) || sid.String != r.SessionID || !size.Valid || size.Int64 < 0 || size.Int64 > openCodeMetadataRowBudget || !kind.Valid || !ignored.Valid || !consistent.Valid || consistent.Int64 != 1 || seenParts[id.String] {
				err = errors.New("invalid OpenCode user part")
				break
			}
			seenParts[id.String] = true
			count++
			total += int(size.Int64) + len(id.String) + len(sid.String)
			if count > openCodeMetadataCountBudget || total > openCodeMetadataTotalBudget {
				err = errors.New("OpenCode part budget exceeded")
				break
			}
			switch kind.String {
			case "text":
				if !text.Valid || len(text.String) > openCodeTextPartLimit {
					err = errors.New("invalid OpenCode user text")
					break
				}
				if ignored.Int64 == 0 && strings.TrimSpace(text.String) != "" {
					messageBytes += len(text.String) + 1
					if messageBytes > openCodeTextMessageLimit {
						err = errors.New("OpenCode message text budget exceeded")
						break
					}
					parts = append(parts, text.String)
				}
			case "tool", "tool_result", "reasoning", "file", "step-start", "step-finish", "snapshot", "patch", "agent", "subtask":
				// Valid non-text parts are never projected into the returned text.
			default:
				err = errors.New("unknown OpenCode user part type")
			}
			if err != nil {
				break
			}
		}
		if err == nil {
			err = rows.Err()
		}
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
		if len(parts) == 0 {
			return nil, errors.New("OpenCode user text unavailable")
		}
		key := OpenCodeDirectUserKey{SessionID: r.SessionID, MessageID: r.NativeKey, Ordinal: r.Offset}
		joined := strings.Join(parts, "\n")
		textTotal += len(joined)
		if textTotal > openCodeTextTotalLimit {
			return nil, errors.New("OpenCode text budget exceeded")
		}
		out[key] = joined
	}
	return out, nil
}
