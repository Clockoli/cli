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
	CompressionOnly bool // every owner was reached via a verified native handoff
	SessionID       string
	ClosedMS        int64
	Evidence        []string
	Usage           *HermesOwnedUsage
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
	if len(spans) == 0 {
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
			// Every restored row needs a verified original. Only actual
			// responses and the predecessor establish billing dependencies.
			if ts < born && parent.Valid && kind == "" {
				ev, e := restoredHermesOwner(ctx, tx, links, sid, id)
				if e != nil || ev == "" {
					return nil, e
				}
				continue
			}
			if kind != "" || direct[id] == "" {
				return nil, nil
			}
			deps[direct[id]] = true
			users++
			continue
		}
		// A restored assistant summary is a synthetic compression record.
		// Accept only a proven start marker of resumed work. The final API
		// count must still match every remaining assistant response exactly.
		if summary {
			if !parent.Valid || role != "assistant" || ts < born || ts >= born+1 {
				return nil, nil
			}
			when, e := localHermesPageTime(ts)
			if e != nil {
				return nil, e
			}
			verified := false
			for _, span := range spans {
				if span.Start == when.UnixMilli() && deps[span.Evidence] {
					verified = true
				}
			}
			if !verified {
				return nil, nil
			}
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
	if responses != calls || users == 0 && (!parent.Valid || len(deps) != 1) {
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
			if ev := links[parent][last.Int64]; ev != "" {
				return ev, nil
			}
			return restoredHermesOwner(ctx, tx, links, parent, last.Int64)
		}
		parent = prior.String
	}
	return "", nil
}

// An earlier physical session can itself end with a restored preamble.
// Do not walk past an actual unlinked request in search of a known owner.
func restoredHermesOwner(ctx context.Context, tx *sql.Tx, links map[string]map[int64]string, sid string, id int64) (string, error) {
	var uid sql.NullString
	var ts float64
	var supported bool
	if e := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('messages') WHERE name='message_uid')").Scan(&supported); e != nil || !supported {
		return "", e
	}
	if e := tx.QueryRowContext(ctx, "SELECT message_uid,timestamp FROM messages WHERE id=? AND session_id=? AND role='user'", id, sid).Scan(&uid, &ts); e != nil {
		return "", e
	}
	if !uid.Valid || uid.String == "" {
		return "", nil
	}
	when, e := localHermesPageTime(ts)
	if e != nil {
		return "", e
	}
	prior, ok, e := hermesOriginal(ctx, tx, LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: id, SessionID: sid, Timestamp: when, MessageUID: uid.String}})
	if !ok || e != nil || prior.SessionID == sid {
		return "", e
	}
	return links[prior.SessionID][prior.ID], nil
}
