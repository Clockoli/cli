//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"
)

// HermesSessionUsage is one indivisible main-stream counter. Evidence
// identifies ownership dependencies, never a division of the bill.
type HermesSessionUsage struct {
	SessionID string
	ClosedMS  int64
	Evidence  []string
	Usage     *HermesOwnedUsage
}

func ReadHermesResources(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string) ([]HermesExecution, []HermesInterval, []HermesSessionUsage, error) {
	var spans []HermesInterval
	var sessions []HermesSessionUsage
	workers, err := readHermesExecutions(ctx, path, start, end, match, &spans, &sessions)
	return workers, spans, sessions, err
}

// Run inside the same read transaction as the native handoff checks.
// A copied history prefix predates physical session creation. Every new
// response must have a proven parent, including work resumed before the
// first direct request. Spans here still include delegated wait time.
func hermesSessionUsage(ctx context.Context, tx *sql.Tx, sid string, start, end time.Time, links map[string]map[int64]string, spans []HermesInterval) (*HermesSessionUsage, error) {
	direct := links[sid]
	if len(direct) == 0 || len(spans) == 0 {
		return nil, nil
	}
	for _, v := range spans {
		if v.Usage != nil {
			return nil, nil
		}
	}
	var supported bool
	if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM pragma_table_info('sessions') WHERE name IN ('rewind_count','api_call_count','created_source','started_at','ended_at'))=5
 AND (SELECT count(*) FROM pragma_table_info('messages') WHERE name IN ('compacted','_compressed_summary','finish_reason'))=3
 AND EXISTS(SELECT 1 FROM pragma_table_info('session_model_usage') WHERE name='task')`).Scan(&supported); err != nil || !supported {
		return nil, err
	}
	var parent sql.NullString
	var born, closed float64
	var calls int64
	err := tx.QueryRowContext(ctx, `SELECT parent_session_id,started_at,ended_at,api_call_count FROM sessions WHERE id=? AND created_source='tui'
 AND rewind_count=0 AND started_at>=? AND ended_at>=started_at AND ended_at<? AND api_call_count>0`, sid, float64(start.UnixMilli())/1000, float64(end.UnixMilli())/1000).Scan(&parent, &born, &closed, &calls)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	deps := map[string]bool{}
	if parent.Valid {
		ev, err := hermesPredecessor(ctx, tx, parent.String, links)
		if err != nil || ev == "" {
			return nil, err
		}
		deps[ev] = true
	}
	usage := hermesOwnedUsage(ctx, tx, sid, nil, end)
	if usage == nil || usage.Counters[4] > usage.Counters[3] {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,timestamp,role,coalesce(finish_reason,''),coalesce(display_kind,''),coalesce(compacted,0),coalesce(_compressed_summary,0)
 FROM messages WHERE session_id=? AND ((role IN ('user','assistant') AND timestamp>=?) OR
 (role='user' AND display_kind IS NULL AND coalesce(_compressed_summary,0)=0 AND coalesce(compacted,0)=0))`, sid, born)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var responses int64
	users := 0
	for rows.Next() {
		var id int64
		var ts float64
		var role, finish, kind string
		var compacted, summary bool
		if err = rows.Scan(&id, &ts, &role, &finish, &kind, &compacted, &summary); err != nil {
			return nil, err
		}
		if ts > closed || compacted {
			return nil, nil
		}
		if role == "user" {
			if summary || kind == "async_delegation_complete" {
				continue
			}
			// A historical prefix is a dependency, not another billable turn.
			if ts < born && parent.Valid && kind == "" {
				var uid sql.NullString
				if err := tx.QueryRowContext(ctx, "SELECT message_uid FROM messages WHERE id=?", id).Scan(&uid); err != nil || !uid.Valid || uid.String == "" {
					return nil, nil
				}
				when, e := localHermesPageTime(ts)
				if e != nil {
					return nil, e
				}
				prior, ok, e := hermesOriginal(ctx, tx, LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: id, SessionID: sid, Timestamp: when, MessageUID: uid.String}})
				if e != nil {
					return nil, e
				}
				ev := links[prior.SessionID][prior.ID]
				if !ok || ev == "" || prior.SessionID == sid {
					return nil, nil
				}
				deps[ev] = true
				continue
			}
			if kind != "" || direct[id] == "" {
				return nil, nil
			}
			deps[direct[id]] = true
			users++
			continue
		}
		if finish != "stop" && finish != "tool_calls" {
			return nil, nil
		}
		when, err := localHermesPageTime(ts)
		if err != nil {
			return nil, err
		}
		ms := when.UnixMilli()
		owner := ""
		for _, part := range spans {
			if part.Start <= ms && part.End >= ms {
				if owner != "" && owner != part.Evidence {
					return nil, nil
				}
				owner = part.Evidence
			}
		}
		if owner == "" {
			return nil, nil
		}
		deps[owner] = true
		responses++
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if users == 0 || responses != calls {
		return nil, nil
	}
	at, err := localHermesPageTime(closed)
	if err != nil {
		return nil, err
	}
	v := &HermesSessionUsage{SessionID: sid, ClosedMS: at.UnixMilli(), Usage: usage}
	for ev := range deps {
		v.Evidence = append(v.Evidence, ev)
	}
	sort.Strings(v.Evidence)
	return v, nil
}

// A compressed session must also agree with its nearest direct predecessor.
// This is an extra dependency. Ancestry cannot substitute for native spans.
func hermesPredecessor(ctx context.Context, tx *sql.Tx, parent string, links map[string]map[int64]string) (string, error) {
	seen := map[string]bool{}
	for parent != "" && !seen[parent] {
		seen[parent] = true
		var prior sql.NullString
		var last sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT parent_session_id,
 (SELECT id FROM messages WHERE session_id=?1 AND role='user' AND display_kind IS NULL
 AND coalesce(_compressed_summary,0)=0 AND coalesce(compacted,0)=0 ORDER BY timestamp DESC,id DESC LIMIT 1)
 FROM sessions WHERE id=?1 AND created_source='tui' AND end_reason='compression' AND rewind_count=0
 AND (SELECT count(*) FROM sessions WHERE parent_session_id=?1 AND created_source='tui')=1`, parent).Scan(&prior, &last)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if last.Valid {
			return links[parent][last.Int64], nil
		}
		parent = prior.String
	}
	return "", nil
}
