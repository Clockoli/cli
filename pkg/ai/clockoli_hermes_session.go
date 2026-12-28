//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"sort"
	"time"

	"github.com/Clockoli/cli/internal/hermesinput"
)

// HermesSessionUsage is one indivisible main-stream counter. Evidence
// identifies ownership dependencies, never a division of the bill.
type HermesSessionUsage struct {
	SnapshotMS      int64
	AnchorTotal     int64
	AnchorOutput    int64
	CompressionOnly bool // every owner was reached via a verified native handoff
	SessionID       string
	ClosedMS        int64
	Evidence        []string
	Usage           *HermesOwnedUsage
}

func ReadHermesResources(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string) ([]HermesExecution, []HermesInterval, []HermesSessionUsage, error) {
	return ReadHermesResourcesWithHistory(ctx, path, start, end, nil, match)
}

// ReadHermesResourcesWithHistory uses explicitly supplied TUI provenance.
// The default SQLite-only path remains closed to unverified steering.
func ReadHermesResourcesWithHistory(ctx context.Context, path string, start, end time.Time, history io.Reader, match func(LocalHermesDateMessage) string, primary ...map[string]string) ([]HermesExecution, []HermesInterval, []HermesSessionUsage, error) {
	var spans []HermesInterval
	var sessions []HermesSessionUsage
	workers, err := readHermesExecutions(ctx, path, start, end, match, &spans, &sessions, history, primary...)
	return workers, spans, sessions, err
}

// Run inside the same read transaction as the native handoff checks.
// A copied history prefix predates physical session creation. Every new
// response must have a proven parent, including work resumed before the
// first direct request. Spans here still include delegated wait time.
func hermesSessionUsage(ctx context.Context, tx *sql.Tx, sid string, start, end time.Time, links map[string]map[int64]string, spans []HermesInterval) (*HermesSessionUsage, error) {
	direct := links[sid]
	if len(spans) == 0 && len(direct) == 0 {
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
	var terminal sql.NullFloat64
	var calls int64
	// Older CLI roots have no creator metadata. Only accept a closed
	// native root; the ledger, response and direct-link checks below still apply.
	legacy := ""
	var sourceColumn bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('sessions') WHERE name='source')").Scan(&sourceColumn); err != nil {
		return nil, err
	}
	if sourceColumn {
		legacy = " OR (" + legacyCLIOrigin + " AND parent_session_id IS NULL AND ended_at IS NOT NULL)"
	}
	var creator string
	fork, err := hermesinput.ExplicitForkSQL(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	var independent bool
	err = tx.QueryRowContext(ctx, `SELECT parent_session_id,started_at,ended_at,api_call_count,coalesce(created_source,''),`+fork+` FROM sessions WHERE id=? AND (created_source IN ('tui','unknown')`+legacy+`)
 AND rewind_count=0 AND started_at>=? AND (ended_at IS NULL OR (ended_at>=started_at AND ended_at<?)) AND api_call_count>0`, sid, float64(start.UnixMilli())/1000, float64(end.UnixMilli())/1000).Scan(&parent, &born, &terminal, &calls, &creator, &independent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if creator == "unknown" {
		proof, e := hermesinput.Deliveries(ctx, tx, sid, born, float64(end.UnixMilli())/1000)
		if e != nil || len(proof) == 0 || len(proof) != len(direct) {
			return nil, e
		}
		for id := range direct {
			if !proof[id] {
				return nil, nil
			}
		}
	}
	closed = terminal.Float64
	if !terminal.Valid {
		// No synthetic close: a provisional counter is anchored at the billing
		// ledger's own update, after a completed turn, with no later activity.
		// Only direct local owners are eligible for provisional accounting.
		if len(direct) == 0 {
			return nil, nil
		}
		var supported bool
		if err := tx.QueryRowContext(ctx, "SELECT count(*)=2 FROM pragma_table_info('session_model_usage') WHERE name IN ('first_seen','last_seen')").Scan(&supported); err != nil || !supported {
			return nil, err
		}
		err := tx.QueryRowContext(ctx, `WITH last AS (SELECT timestamp,role,finish_reason FROM messages WHERE session_id=?1 ORDER BY timestamp DESC,id DESC LIMIT 1)
    SELECT max(last_seen) FROM session_model_usage WHERE session_id=?1 AND task=''
    HAVING count(*)>0 AND count(first_seen)=count(*) AND count(last_seen)=count(*) AND min(first_seen)>=?2 AND max(last_seen)<?3
    AND min(last_seen-first_seen)>=0 AND (SELECT role='assistant' AND finish_reason='stop' FROM last)
    AND max(last_seen)>=(SELECT timestamp FROM last) AND max(last_seen)<(SELECT timestamp+1 FROM last)`, sid, born, float64(end.UnixMilli())/1000).Scan(&closed)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	deps := map[string]bool{}
	var predecessor string
	if parent.Valid && !independent {
		ev, err := hermesPredecessor(ctx, tx, parent.String, links)
		if err != nil || ev == "" {
			return nil, err
		}
		predecessor = ev
		deps[ev] = true
	}
	usage := hermesOwnedUsage(ctx, tx, sid, nil, end)
	if usage == nil || usage.Counters[4] > usage.Counters[3] {
		return nil, nil
	}
	// Compacted originals are evidence only if the snapshot preserves
	// native identities. Count a restored copy of a response once.
	filter := hermesOriginalRows(ctx, tx)
	rows, err := tx.QueryContext(ctx, `SELECT id,timestamp,role,coalesce(finish_reason,''),coalesce(display_kind,''),coalesce(compacted,0),coalesce(_compressed_summary,0)
 FROM messages WHERE session_id=? AND ((role IN ('user','assistant') AND timestamp>=?) OR
 (role='user' AND display_kind IS NULL AND coalesce(_compressed_summary,0)=0 AND coalesce(compacted,0)=0))`+filter+` ORDER BY timestamp,id`, sid, born)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var responses, folded int64
	users := 0
	directOwner := ""
	for rows.Next() {
		var id int64
		var ts float64
		var role, finish, kind string
		var compacted, summary bool
		if err = rows.Scan(&id, &ts, &role, &finish, &kind, &compacted, &summary); err != nil {
			return nil, err
		}
		if ts > closed || (compacted && filter == "") {
			return nil, nil
		}
		if role == "user" {
			if kind == "async_delegation_complete" {
				directOwner = ""
			}
			if summary || kind == "async_delegation_complete" {
				continue
			}
			// Every restored row needs a verified original. Only actual
			// responses and the predecessor establish billing dependencies.
			if ts < born && parent.Valid && kind == "" {
				if independent {
					if filter == "" {
						return nil, nil
					}
					var copied bool
					if err := tx.QueryRowContext(ctx, `SELECT count(*)=1 FROM messages c JOIN messages p
 ON p.session_id=?2 AND p.role=c.role AND p.message_uid=c.message_uid AND p.timestamp=c.timestamp
 AND p.content IS c.content AND p.display_kind IS c.display_kind AND coalesce(p._compressed_summary,0)=0
 WHERE c.id=?1 AND c.message_uid<>''`, id, parent.String).Scan(&copied); err != nil || !copied {
						return nil, err
					}
					continue
				}
				// A verified pre-birth copy supplies context, not usage.
				// The active predecessor above still requires a live link.
				_, ok, e := restoredHermesOriginal(ctx, tx, sid, id)
				if e != nil || !ok {
					return nil, e
				}
				continue
			}
			if kind == "process_complete" || (kind == "" && direct[id] == "" && (hermesRetry(ctx, tx, id) || hermesRestated(ctx, tx, id))) {
				directOwner = ""
				// Only an interval established by the native lifecycle reader
				// can absorb a system continuation.
				if kind == "" && hermesFoldedRetry(ctx, tx, id, born) {
					folded++
				}
				covered := false
				when, e := localHermesPageTime(ts)
				if e != nil {
					return nil, e
				}
				for _, part := range spans {
					if part.Start <= when.UnixMilli() && part.End >= when.UnixMilli() && (kind != "process_complete" || part.Start == when.UnixMilli()) {
						deps[part.Evidence] = true
						covered = true
					}
				}
				if !covered && kind == "process_complete" {
					owner, err := hermesCallbackOwner(ctx, tx, sid, id, direct)
					if err != nil {
						return nil, err
					}
					if owner != "" {
						// The native dispatch and callback establish ownership,
						// even when their active wall-clock interval is unknown.
						directOwner, deps[owner], covered = owner, true, true
					}
				}
				if !covered {
					return nil, nil
				}
				continue
			}
			// Only the verified resource reader populates direct for steering.
			if (kind != "" && kind != "steer") || direct[id] == "" {
				return nil, nil
			}
			deps[direct[id]] = true
			directOwner = ""
			if kind == "" {
				directOwner = direct[id]
			}
			users++
			continue
		}
		// A restored assistant summary is a synthetic compression record.
		// Accept only a proven start marker of resumed work. The final API
		// count must still match every remaining assistant response exactly.
		if summary {
			// An in-place summary can wrap a real response. Its original
			// (same native UID and timestamp) is checked independently.
			if compactSummaryCopy(ctx, tx, id) {
				continue
			}
			if !parent.Valid || independent || role != "assistant" || ts < born || ts >= born+1 {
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
		// Markers are not API responses. Incomplete model responses can
		// be billed. Require exact call-count and ledger agreement below.
		if finish == "" && (kind == "hidden" || kind == "failed_turn") {
			directOwner = ""
			continue
		}
		if finish != "stop" && finish != "tool_calls" && finish != "incomplete" {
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
		// A direct terminal answer immediately after a redirect is one
		// response with no independent measured start. Bind the dependency
		// without manufacturing an interval from the steer timestamp.
		if owner == "" && finish == "stop" && kind == "" && len(direct) > 0 {
			var previous sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT (SELECT CASE WHEN role='user' AND display_kind='steer' AND timestamp<?3 THEN id END
 FROM messages WHERE session_id=?1 AND id<?2 ORDER BY id DESC LIMIT 1)`, sid, id, ts).Scan(&previous)
			if err != nil {
				return nil, err
			}
			if previous.Valid {
				owner = direct[previous.Int64]
			}
		}
		if owner == "" && kind == "" {
			// A linked direct input owns subsequent main responses before
			// the next native user boundary. Timing coverage is not needed
			// to prove this ordering. System resumes still need their own proof.
			owner = directOwner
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
	// With no new input, a second owner needs an independently linked
	// dispatch receipt. Store publication still requires a single task.
	if users == 0 {
		if !parent.Valid || independent {
			return nil, nil
		}
		for _, part := range spans {
			if !part.receipt && part.Evidence != predecessor {
				return nil, nil
			}
		}
	}
	if responses+folded != calls {
		return nil, nil
	}
	at, err := localHermesPageTime(closed)
	if err != nil {
		return nil, err
	}
	v := &HermesSessionUsage{SessionID: sid, ClosedMS: at.UnixMilli(), Usage: usage}
	if !terminal.Valid {
		v.SnapshotMS = v.ClosedMS
		v.ClosedMS = 0
	}
	for ev := range deps {
		v.Evidence = append(v.Evidence, ev)
	}
	sort.Strings(v.Evidence)
	return v, nil
}

func hermesCallbackOwner(ctx context.Context, tx *sql.Tx, session string, callback int64, direct map[int64]string) (string, error) {
	var supported bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*)=4 FROM pragma_table_info('messages')
 WHERE name IN ('content','tool_name','tool_calls','tool_call_id')`).Scan(&supported); err != nil || !supported {
		return "", err
	}
	var note string
	err := tx.QueryRowContext(ctx, `SELECT content FROM messages WHERE id=? AND session_id=? AND role='user'
 AND display_kind='process_complete' AND octet_length(content)<=65536`, callback, session).Scan(&note)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	process := hermesProcess.FindStringSubmatch(note)
	if len(process) != 2 {
		return "", nil
	}
	var count int
	var owner sql.NullInt64
	err = tx.QueryRowContext(ctx, `WITH terminal AS (
 SELECT id,timestamp,tool_call_id FROM messages WHERE session_id=?1 AND id<?2 AND role='tool'
 AND tool_name='terminal' AND tool_call_id<>'' AND timestamp<(SELECT timestamp FROM messages WHERE id=?2)
 AND CASE WHEN octet_length(content)<=65536 AND json_valid(content) THEN
 json_extract(content,'$.session_id')=?3 AND json_extract(content,'$.notify_on_complete')=1
 AND json_extract(content,'$.exit_code')=0 END`+hermesOriginalRows(ctx, tx)+`
 ), dispatch AS (
 SELECT DISTINCT t.id AS result,a.id,a.timestamp FROM terminal t JOIN messages a ON a.session_id=?1
 AND a.role='assistant' AND a.id<t.id AND a.timestamp<=t.timestamp AND a.finish_reason='tool_calls'
 JOIN json_each(CASE WHEN octet_length(a.tool_calls)<=65536 AND json_valid(a.tool_calls) THEN a.tool_calls END) call
 ON CASE WHEN call.type='object' THEN json_extract(call.value,'$.id')=t.tool_call_id
 OR json_extract(call.value,'$.call_id')=t.tool_call_id END
 )
 SELECT count(*),min((SELECT u.id FROM messages u WHERE u.session_id=?1 AND u.role='user'
 AND (u.display_kind IS NULL OR u.display_kind='steer') AND coalesce(u._compressed_summary,0)=0
 AND (u.timestamp,u.id)<(dispatch.timestamp,dispatch.id) ORDER BY u.timestamp DESC,u.id DESC LIMIT 1))
 FROM dispatch HAVING (SELECT count(*) FROM terminal)=1`, session, callback, process[1]).Scan(&count, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil || count != 1 || !owner.Valid {
		return "", err
	}
	return direct[owner.Int64], nil
}

// A compressed session must also agree with its nearest direct predecessor.
// This is an extra dependency. Ancestry cannot substitute for native spans.
func hermesPredecessor(ctx context.Context, tx *sql.Tx, parent string, links map[string]map[int64]string) (string, error) {
	fork, err := hermesinput.ExplicitForkSQL(ctx, tx, "c.")
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for parent != "" && !seen[parent] {
		seen[parent] = true
		var prior sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT parent_session_id
 FROM sessions WHERE id=?1 AND created_source='tui' AND end_reason='compression' AND rewind_count=0
 AND (SELECT count(*) FROM sessions c WHERE c.parent_session_id=?1 AND c.created_source='tui' AND NOT (`+fork+`))=1`, parent).Scan(&prior)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM messages WHERE session_id=?1 AND role='user'
 AND (display_kind IS NULL OR display_kind='steer') AND coalesce(_compressed_summary,0)=0
 AND coalesce(compacted,0)=0 ORDER BY timestamp DESC,id DESC LIMIT 128`, parent)
		if err != nil {
			return "", err
		}
		var candidates []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return "", err
			}
			candidates = append(candidates, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", err
		}
		rows.Close()
		for _, id := range candidates {
			if hermesRetry(ctx, tx, id) || hermesRestated(ctx, tx, id) {
				continue
			}
			if ev := links[parent][id]; ev != "" {
				return ev, nil
			}
			return restoredHermesOwner(ctx, tx, links, parent, id)
		}
		if len(candidates) == 128 {
			return "", nil
		}
		parent = prior.String
	}
	return "", nil
}

// An earlier physical session can itself end with a restored preamble.
// Do not walk past an actual unlinked request in search of a known owner.
func restoredHermesOwner(ctx context.Context, tx *sql.Tx, links map[string]map[int64]string, sid string, id int64) (string, error) {
	prior, ok, e := restoredHermesOriginal(ctx, tx, sid, id)
	if !ok || e != nil {
		return "", e
	}
	return links[prior.SessionID][prior.ID], nil
}

func restoredHermesOriginal(ctx context.Context, tx *sql.Tx, sid string, id int64) (LocalHermesDateMessage, bool, error) {
	var uid sql.NullString
	var ts float64
	var supported bool
	if e := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('messages') WHERE name='message_uid')").Scan(&supported); e != nil || !supported {
		return LocalHermesDateMessage{}, false, e
	}
	if e := tx.QueryRowContext(ctx, "SELECT message_uid,timestamp FROM messages WHERE id=? AND session_id=? AND role='user'", id, sid).Scan(&uid, &ts); e != nil {
		return LocalHermesDateMessage{}, false, e
	}
	if !uid.Valid || uid.String == "" {
		return LocalHermesDateMessage{}, false, nil
	}
	when, e := localHermesPageTime(ts)
	if e != nil {
		return LocalHermesDateMessage{}, false, e
	}
	prior, ok, e := hermesOriginal(ctx, tx, LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: id, SessionID: sid, Timestamp: when, MessageUID: uid.String}})
	if !ok || e != nil || prior.SessionID == sid {
		return LocalHermesDateMessage{}, false, e
	}
	return prior, true, nil
}

func compactSummaryCopy(ctx context.Context, tx *sql.Tx, id int64) bool {
	var ok bool
	return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages m JOIN messages orig
 ON orig.session_id=m.session_id AND orig.timestamp=m.timestamp AND orig.message_uid=m.message_uid
 WHERE m.id=? AND m.message_uid<>'' AND m.role='assistant' AND orig.role=m.role AND orig.id<m.id
 AND orig.finish_reason=m.finish_reason AND orig._compressed_summary=0)`, id).Scan(&ok) == nil && ok
}

// Hermes turn_truncation.continue_codex_incomplete: the first replayable
// incomplete gets a bare retry. An immediate native nudge after it proves
// another attempt, even if identical visible output refreshed the same row.
// Require a reset before this sequence and a completed model step after it.
// This is a minimum call count, never a fabricated response or usage event.
func hermesFoldedRetry(ctx context.Context, tx *sql.Tx, id int64, born float64) bool {
	if !hermesRetry(ctx, tx, id) {
		return false
	}
	var ok bool
	err := tx.QueryRowContext(ctx, `WITH trail AS (
 SELECT id,session_id,role,finish_reason,content,timestamp,display_kind,platform_message_id,display_metadata,active,compacted,_compressed_summary,codex_reasoning_items FROM messages WHERE session_id=(SELECT session_id FROM messages WHERE id=?1)
 AND timestamp>=?2 AND id<=?1 ORDER BY id DESC LIMIT 2
 )
 SELECT EXISTS(SELECT 1 FROM trail u JOIN trail a ON a.id<u.id
 WHERE u.id=?1 AND u.platform_message_id IS NULL AND u.display_metadata IS NULL
 AND u.active=1 AND a.active=1 AND a.compacted=0 AND u.compacted=0
 AND a.role='assistant' AND a.finish_reason='incomplete' AND a.display_kind IS NULL
 AND a.timestamp<u.timestamp AND coalesce(a.content,'')='' AND a._compressed_summary=0
 AND json_valid(a.codex_reasoning_items) AND json_extract(a.codex_reasoning_items,'$[0].type')='reasoning'
 AND (SELECT finish_reason IN ('stop','tool_calls') FROM messages
 WHERE session_id=a.session_id AND id<a.id AND timestamp>=?2 AND role='assistant' ORDER BY id DESC LIMIT 1)
 AND (SELECT role='assistant' AND finish_reason IN ('stop','tool_calls') AND timestamp>u.timestamp FROM messages
 WHERE session_id=u.session_id AND id>u.id ORDER BY id LIMIT 1))`, id, born).Scan(&ok)
	return err == nil && ok
}
