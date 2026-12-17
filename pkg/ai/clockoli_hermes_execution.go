//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

var delegationID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
var nativeDuration = regexp.MustCompile(`(?m)^[0-9]{2}:[0-9]{2}:[0-9]{2} final +\| status=completed duration=([0-9]+(?:\.[0-9]+)?)s(?: |$)`)
var nativeEnd = regexp.MustCompile(`(?m)^[0-9]{2}:[0-9]{2}:[0-9]{2} final +\| end status=completed(?: |$)`)

// Never follow a transcript path supplied by message content. Read only
// the native header and bounded tail under this profile's delegation cache.
func hermesDuration(home, delegation string, index int, reported string) *int64 {
	if !delegationID.MatchString(delegation) || index < 0 {
		return nil
	}
	name := fmt.Sprintf("task-%d.log", index)
	if filepath.Join(home, "cache", "delegation", "live", delegation, name) != reported {
		return nil
	}
	root, e := os.OpenRoot(home)
	if e != nil {
		return nil
	}
	defer root.Close()
	rel := ""
	for _, part := range []string{"cache", "delegation", "live", delegation, name} {
		rel = filepath.Join(rel, part)
		info, e := root.Lstat(rel)
		if e != nil || info.Mode()&os.ModeSymlink != 0 || part == name && !info.Mode().IsRegular() {
			return nil
		}
	}
	f, e := root.Open(rel)
	if e != nil {
		return nil
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() {
		return nil
	}
	prefix := []byte(fmt.Sprintf("=== Hermes subagent live transcript ===\ndelegation: %s   task: %d\n", delegation, index))
	buf := make([]byte, len(prefix))
	if _, e = f.ReadAt(buf, 0); e != nil || !bytes.Equal(prefix, buf) {
		return nil
	}
	n := min(info.Size(), int64(8192))
	tail := make([]byte, n)
	if _, e = f.ReadAt(tail, info.Size()-n); e != nil {
		return nil
	}
	if n < info.Size() {
		if at := bytes.IndexByte(tail, '\n'); at >= 0 {
			tail = tail[at+1:]
		} else {
			return nil
		}
	}
	hits := nativeDuration.FindAllSubmatchIndex(tail, 2)
	end := nativeEnd.FindAllIndex(tail, 2)
	if len(hits) != 1 || len(end) != 1 || end[0][0] <= hits[0][1] {
		return nil
	}
	sec, e := strconv.ParseFloat(string(tail[hits[0][2]:hits[0][3]]), 64)
	if e != nil || sec < 0 || sec >= float64(math.MaxInt64)/1000 {
		return nil
	}
	ms := int64(math.Round(sec * 1000))
	return &ms
}

type HermesExecution struct {
	Usage                       *HermesOwnedUsage
	Evidence, Delegation, Child string
	Index                       int
	CompletedMS                 int64
	DurationMS                  *int64
}

// Only matched direct instructions cause a targeted delegation lookup. A
// compression copy cannot own work dispatched in another native session.
func ReadHermesExecutions(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string) ([]HermesExecution, error) {
	return readHermesExecutions(ctx, path, start, end, match, nil, nil)
}

type HermesInterval struct {
	Usage      *HermesOwnedUsage
	SessionID  string
	Evidence   string
	Start, End int64
	Partial    bool
}

func ReadHermesWork(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string) ([]HermesExecution, []HermesInterval, error) {
	var spans []HermesInterval
	workers, err := readHermesExecutions(ctx, path, start, end, match, &spans, nil)
	return workers, spans, err
}
func readHermesExecutions(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string, parents *[]HermesInterval, sessions *[]HermesSessionUsage) ([]HermesExecution, error) {
	var out []HermesExecution
	direct := map[string]map[int64]string{}
	localOwner := map[string]bool{}
	seen := map[string]bool{}
	charged := map[int64]bool{}
	err := streamHermesWindow(ctx, path, start, end, true, func([]LocalHermesDateMessage, []LocalHermesSessionRow) error { return nil }, func(tx *sql.Tx, m LocalHermesDateMessage) error {
		ev := match(m)
		if ev == "" {
			return nil
		}
		if seen[ev] {
			return nil
		}
		original, ok, err := hermesOriginal(ctx, tx, m)
		if err != nil || !ok {
			return err
		}
		// SQLite row identity is unique within this source snapshot.
		if charged[original.ID] {
			return nil
		}
		charged[original.ID] = true
		seen[ev] = true
		restored := original.SessionID != m.SessionID
		if !restored {
			localOwner[m.SessionID] = true
		}
		m = original
		if sessions != nil {
			if direct[m.SessionID] == nil {
				direct[m.SessionID] = map[int64]string{}
			}
			direct[m.SessionID][m.ID] = ev
		}
		ops, e := hermesChildren(ctx, tx, path, m, ev, end)
		if e != nil {
			return e
		}
		if parents != nil {
			owned := map[string]bool{}
			for _, op := range ops {
				owned[op.Delegation] = true
			}
			spans, e := hermesParent(ctx, tx, m, end, owned)
			if e != nil {
				return e
			}
			additional, resumed, err := compressedHermesWork(ctx, tx, path, m, ev, end, ops)
			if err != nil {
				return err
			}
			ops = append(ops, additional...)
			for i := range ops {
				ops[i].Usage = hermesOwnedUsage(ctx, tx, ops[i].Child, nil, end)
			}
			if !restored && len(spans) == 1 && !spans[0].Partial && len(resumed) == 0 {
				spans[0].Usage = hermesOwnedUsage(ctx, tx, m.SessionID, &m, end)
			}
			for _, span := range append(spans, resumed...) {
				span.Evidence = ev
				*parents = append(*parents, span)
			}
		}
		out = append(out, ops...)
		return nil
	}, func(tx *sql.Tx) error {
		if sessions == nil {
			return nil
		}
		bySession := map[string][]HermesInterval{}
		for _, v := range *parents {
			bySession[v.SessionID] = append(bySession[v.SessionID], v)
		}
		for sid := range bySession {
			v, err := hermesSessionUsage(ctx, tx, sid, start, end, direct, bySession[sid])
			if err != nil {
				return err
			}
			if v != nil {
				v.CompressionOnly = !localOwner[sid]
				*sessions = append(*sessions, *v)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// An ambiguous owner is excluded even if two tasks share a goal.
	children, operations := map[string]int{}, map[string]int{}
	for _, v := range out {
		children[v.Child]++
		operations[fmt.Sprint(v.Delegation, "/", v.Index)]++
	}
	unique := out[:0]
	for _, v := range out {
		if children[v.Child] == 1 && operations[fmt.Sprint(v.Delegation, "/", v.Index)] == 1 {
			unique = append(unique, v)
		}
	}
	return unique, nil
}

func hermesChildren(ctx context.Context, tx *sql.Tx, path string, m LocalHermesDateMessage, ev string, end time.Time) ([]HermesExecution, error) {
	// Stop at the next direct request in the same native parent. Results
	// from other tools never enter the JSON projection.
	var lo, hi float64
	e := tx.QueryRowContext(ctx, `SELECT p.timestamp,coalesce((SELECT min(timestamp) FROM messages
 WHERE session_id=p.session_id AND timestamp>=p.timestamp AND (timestamp>p.timestamp OR id>p.id)
 AND role='user' AND (?4 OR (display_kind IS NULL AND coalesce(_compressed_summary,0)=0 AND NOT (`+hermesInternalResume+`)))),?1)
 FROM messages p WHERE p.id=?2 AND p.session_id=?3`, float64(end.UnixMilli())/1000, m.ID, m.SessionID, m.DisplayKind.String == "async_delegation_complete").Scan(&lo, &hi)
	if e != nil {
		return nil, e
	}
	hi = min(hi, float64(end.UnixMilli())/1000)
	const q = `WITH dispatch AS MATERIALIZED (
 SELECT CASE WHEN octet_length(content)<=65536 AND json_valid(content) THEN content END AS data
 FROM messages WHERE session_id=? AND timestamp>=? AND timestamp<? AND role='tool' AND tool_name='delegate_task' AND tool_call_id IS NOT NULL)
 SELECT json_extract(data,'$.delegation_id'),g.key,g.value,json_extract(data,'$.live_transcripts['||g.key||']')
 FROM dispatch,json_each(data,'$.goals') g
 WHERE json_extract(data,'$.status')='dispatched' AND json_extract(data,'$.mode')='background'
 AND json_type(data,'$.goals')='array' AND json_type(data,'$.live_transcripts')='array'
 AND json_array_length(data,'$.goals')=json_array_length(data,'$.live_transcripts') AND g.type='text'`
	rows, e := tx.QueryContext(ctx, q, m.SessionID, lo, hi)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []HermesExecution
	for rows.Next() {
		var did, goal, file sql.NullString
		var index int
		if e = rows.Scan(&did, &index, &goal, &file); e != nil {
			return nil, e
		}
		if !delegationID.MatchString(did.String) || goal.String == "" || !file.Valid {
			continue
		}
		// Require one native child request containing this complete dispatched
		// goal. Parent lineage and the direct request boundary are mandatory.
		var child sql.NullString
		var count int
		var started, ended sql.NullFloat64
		e = tx.QueryRowContext(ctx, `SELECT count(*),min(s.id),min(s.started_at),min(s.ended_at)
 FROM sessions s WHERE s.parent_session_id=?1 AND s.source='subagent' AND s.created_source='subagent'
 AND s.started_at>=?2 AND s.started_at<?3 AND s.ended_at>=s.started_at AND s.ended_at<?4 AND s.end_reason='agent_close'
 AND (SELECT count(*)=1 AND max(instr(m.content,?5)>0) FROM messages m WHERE m.session_id=s.id AND role='user' AND display_kind IS NULL AND coalesce(_compressed_summary,0)=0)`, m.SessionID, lo, hi, float64(end.UnixMilli())/1000, goal.String).Scan(&count, &child, &started, &ended)
		if e != nil {
			return nil, e
		}
		if count != 1 || !child.Valid || !ended.Valid || !started.Valid {
			continue
		}
		completion, e := localHermesPageTime(ended.Float64)
		if e != nil {
			return nil, e
		}
		duration := hermesDuration(filepath.Dir(path), did.String, index, file.String)
		if duration != nil && float64(*duration) > math.Ceil((ended.Float64-started.Float64)*1000)+1000 {
			duration = nil
		}
		out = append(out, HermesExecution{Evidence: ev, Delegation: did.String, Child: child.String, Index: index, CompletedMS: completion.UnixMilli(), DurationMS: duration})
	}
	return out, rows.Err()
}

var hermesResume = regexp.MustCompile(`^\[ASYNC DELEGATION BATCH COMPLETE — ([a-zA-Z0-9_-]{1,128})\]`)

// Read only lifecycle metadata in the direct request's own session. A stop
// closes the interval even when the TUI remains open. Only a native receipt
// for an owned delegation can reopen it. No tool body is needed here.
func hermesParent(ctx context.Context, tx *sql.Tx, m LocalHermesDateMessage, end time.Time, owned map[string]bool) ([]HermesInterval, error) {
	var supported int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('messages') WHERE name='finish_reason'").Scan(&supported); err != nil || supported == 0 {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT role,timestamp,coalesce(display_kind,''),coalesce(finish_reason,''),coalesce(tool_name,''),
 CASE WHEN role='user' AND display_kind='async_delegation_complete' THEN substr(content,1,180) ELSE '' END
 FROM messages WHERE session_id=?1 AND timestamp>=(SELECT timestamp FROM messages WHERE id=?2)
 AND id>?2 AND timestamp<?3 ORDER BY timestamp,id`, m.SessionID, m.ID, float64(end.UnixMilli())/1000)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HermesInterval
	start, last := m.Timestamp.UnixMilli(), m.Timestamp.UnixMilli()
	closePart := func(partial bool) {
		if start > 0 && last > start {
			out = append(out, HermesInterval{SessionID: m.SessionID, Start: start, End: last, Partial: partial})
		}
		start = 0
	}
	for rows.Next() {
		var role, display, finish, tool string
		var note sql.NullString
		var ts float64
		if err = rows.Scan(&role, &ts, &display, &finish, &tool, &note); err != nil {
			return nil, err
		}
		t, e := localHermesPageTime(ts)
		if e != nil {
			return nil, e
		}
		ms := t.UnixMilli()
		if role == "user" {
			closePart(true)
			if display != "async_delegation_complete" {
				break
			}
			match := hermesResume.FindStringSubmatch(note.String)
			if len(match) != 2 || !owned[match[1]] {
				break
			}
			start, last = ms, ms
			continue
		}
		if start == 0 {
			continue
		}
		// A hidden interruption without a finish marker is not an operation.
		if role == "assistant" && display == "hidden" && finish == "" {
			closePart(true)
			continue
		}
		if role != "assistant" && role != "tool" {
			break
		}
		if role == "tool" && (tool == "clarify" || tool == "ask_user") {
			// This synchronous tool blocks on human input. Resume when it returns.
			closePart(true)
			start = ms
		}
		last = ms
		if role == "assistant" && finish == "stop" {
			closePart(false)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	// Compression or an unfinished turn supplies a lower bound through
	// its last observed operation only. Do not bridge to the next message.
	closePart(true)
	return out, nil
}

// A unique TUI compression successor needs either a live tool handoff or
// a fresh receipt for a verified dispatch. Mere ancestry is insufficient.
func compressedHermesWork(ctx context.Context, tx *sql.Tx, path string, m LocalHermesDateMessage, ev string, end time.Time, initial []HermesExecution) ([]HermesExecution, []HermesInterval, error) {
	var hasUID bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('messages') WHERE name='message_uid')").Scan(&hasUID); err != nil {
		return nil, nil, err
	}
	var ops []HermesExecution
	var spans []HermesInterval
	pending := make(map[string]int64)
	register := func(work []HermesExecution) {
		for _, op := range work {
			pending[op.Delegation] = max(pending[op.Delegation], op.CompletedMS)
		}
	}
	register(initial)
	seen := map[string]bool{m.SessionID: true}
	for hasUID || len(pending) > 0 {
		var count int
		var next sql.NullString
		var born sql.NullFloat64
		err := tx.QueryRowContext(ctx, `SELECT count(*),min(c.id),min(c.started_at)
 FROM sessions p JOIN sessions c ON c.parent_session_id=p.id AND c.created_source='tui'
 WHERE p.id=?1 AND p.created_source='tui' AND p.end_reason='compression'
 AND NOT EXISTS(SELECT 1 FROM messages WHERE session_id=?1 AND role='user'
 AND display_kind IS NULL AND coalesce(_compressed_summary,0)=0 AND NOT (`+hermesInternalResume+`)
 AND (timestamp,id)> (SELECT timestamp,id FROM messages WHERE id=?2))`, m.SessionID, m.ID).Scan(&count, &next, &born)
		if err != nil {
			return nil, nil, err
		}
		if count != 1 || !next.Valid || seen[next.String] || !born.Valid || born.Float64 < float64(m.Timestamp.UnixMilli())/1000 || born.Float64 >= float64(end.UnixMilli())/1000 {
			break
		}
		seen[next.String] = true
		if hasUID {
			resume, ok, e := hermesToolHandoff(ctx, tx, m, next.String, born.Float64, end, pending)
			if e != nil {
				return nil, nil, e
			}
			if ok {
				work, e := hermesChildren(ctx, tx, path, resume, ev, end)
				if e != nil {
					return nil, nil, e
				}
				register(work)
				owned := map[string]bool{}
				for d := range pending {
					owned[d] = true
				}
				parts, e := hermesParent(ctx, tx, resume, end, owned)
				if e != nil {
					return nil, nil, e
				}
				ops = append(ops, work...)
				spans = append(spans, parts...)
				m = resume
				continue
			}
		}
		if len(pending) == 0 {
			break
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,timestamp,coalesce(display_kind,''),
 CASE WHEN display_kind='async_delegation_complete' THEN substr(content,1,180) ELSE '' END
 FROM messages WHERE session_id=? AND role='user' AND timestamp>=? AND timestamp<?
 AND coalesce(_compressed_summary,0)=0 ORDER BY timestamp,id`, next.String, born.Float64, float64(end.UnixMilli())/1000)
		if err != nil {
			return nil, nil, err
		}
		type receipt struct {
			id        int64
			timestamp float64
			kind      string
			note      sql.NullString
		}
		var receipts []receipt
		for rows.Next() {
			var r receipt
			if err = rows.Scan(&r.id, &r.timestamp, &r.kind, &r.note); err != nil {
				rows.Close()
				return nil, nil, err
			}
			receipts = append(receipts, r)
			if r.kind == "" {
				break
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, nil, err
		}
		continued := false
		for _, r := range receipts {
			if r.kind == "process_complete" {
				continue
			}
			match := hermesResume.FindStringSubmatch(r.note.String)
			if r.kind != "async_delegation_complete" || len(match) != 2 {
				return ops, spans, nil
			}
			completed, ok := pending[match[1]]
			when, err := localHermesPageTime(r.timestamp)
			if err != nil {
				return nil, nil, err
			}
			if !ok || when.UnixMilli() < completed {
				return ops, spans, nil
			}
			delete(pending, match[1])
			continued = true
			m = LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: r.id, SessionID: next.String, Timestamp: when}, DisplayKind: sql.NullString{String: r.kind, Valid: true}}
			// Stop both reads at the very next user-role event. Each following
			// receipt must prove its own link, even in the same session.
			work, err := hermesChildren(ctx, tx, path, m, ev, end)
			if err != nil {
				return nil, nil, err
			}
			parts, err := hermesParent(ctx, tx, m, end, nil)
			if err != nil {
				return nil, nil, err
			}
			register(work)
			ops = append(ops, work...)
			spans = append(spans, parts...)
		}
		if !continued {
			break
		}
	}
	return ops, spans, nil
}

// Only native recovery envelopes attached to a matching lifecycle marker
// can be transparent to the ownership check. User-authored prose is a boundary.
const hermesInternalResume = `(coalesce(substr(content,1,64),'') LIKE '[Your active task list was preserved across context compression]%' AND EXISTS(
 SELECT 1 FROM messages marker WHERE marker.session_id=messages.session_id AND marker._compressed_summary=1 AND marker.timestamp<=messages.timestamp AND messages.timestamp-marker.timestamp<1))
 OR (coalesce(content,'')='[System: Your previous response contained only internal reasoning and never produced a visible answer or tool call. Do not keep thinking. Produce your final answer as plain text now (or make the tool call you were planning).]' AND EXISTS(
 SELECT 1 FROM messages marker WHERE marker.session_id=messages.session_id AND marker.display_kind IN ('process_complete','internal_notification') AND marker.timestamp<=messages.timestamp AND messages.timestamp-marker.timestamp<30))`

// The last operation of the interrupted request must be a tool result,
// copied with the same native UID, time and call ID into a fresh summary.
// Never read tool bodies or charge the gap across the compression boundary.
func hermesToolHandoff(ctx context.Context, tx *sql.Tx, m LocalHermesDateMessage, next string, born float64, end time.Time, pending map[string]int64) (LocalHermesDateMessage, bool, error) {
	var out LocalHermesDateMessage
	var id int64
	var stamp, ts float64
	var role, note string
	err := tx.QueryRowContext(ctx, `WITH tail AS (
 SELECT id,role,message_uid,tool_call_id,tool_name,timestamp,display_kind FROM messages
 WHERE session_id=?1 AND id>?2 AND timestamp>=(SELECT timestamp FROM messages WHERE id=?2)
 ORDER BY timestamp DESC,id DESC LIMIT 1)
 SELECT marker.id,marker.timestamp,tail.role,tail.timestamp,
 CASE WHEN tail.role='user' THEN (SELECT substr(content,1,180) FROM messages WHERE id=tail.id) ELSE '' END
 FROM messages marker CROSS JOIN tail
 WHERE marker.session_id=?3 AND marker._compressed_summary=1
 AND marker.timestamp>=?4 AND marker.timestamp<?5
 AND ((marker.role='user' AND (SELECT count(*) FROM messages WHERE session_id=?3 AND _compressed_summary=1 AND timestamp>=?4)=1)
 OR (marker.role='assistant' AND tail.role='tool' AND marker.timestamp<?4+1
 AND (SELECT count(*) FROM messages WHERE session_id=?3 AND _compressed_summary=1 AND timestamp>=?4 AND timestamp<?4+1)=1
 AND EXISTS(SELECT 1 FROM messages WHERE session_id=?3 AND message_uid=tail.message_uid AND id>marker.id)))
 AND NOT EXISTS(SELECT 1 FROM messages direct WHERE direct.session_id=?3 AND direct.timestamp>=?4 AND direct.timestamp<marker.timestamp AND direct.role='user' AND coalesce(direct._compressed_summary,0)=0)
 AND ((SELECT count(*) FROM tail t JOIN messages copy ON copy.session_id=?3 AND copy.message_uid=t.message_uid
 AND copy.role='tool' AND copy.tool_call_id=t.tool_call_id AND copy.tool_name=t.tool_name AND copy.timestamp=t.timestamp
 WHERE t.role='tool' AND t.message_uid<>'' AND t.tool_call_id<>'' AND t.timestamp<?4 AND t.tool_name NOT IN ('ask_user','clarify'))=1
 OR (tail.role='user' AND tail.display_kind='async_delegation_complete' AND tail.timestamp<?4 AND
 (SELECT count(*) FROM messages copy JOIN messages orig ON orig.id=tail.id
 WHERE copy.session_id=?3 AND copy.timestamp=tail.timestamp AND copy.role='user' AND copy.display_kind=tail.display_kind
 AND octet_length(orig.content)<=65536 AND copy.content=orig.content)=1))`, m.SessionID, m.ID, next, born, float64(end.UnixMilli())/1000).Scan(&id, &stamp, &role, &ts, &note)
	if err == sql.ErrNoRows {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	// Hermes can reissue the last completion with a new message UID.
	// Require the exact receipt, original timestamp and owned delegation.
	if role == "user" {
		match := hermesResume.FindStringSubmatch(note)
		if len(match) != 2 {
			return out, false, nil
		}
		completed, ok := pending[match[1]]
		if !ok || completed > int64(ts*1000) {
			return out, false, nil
		}
		delete(pending, match[1])
	}
	t, e := localHermesPageTime(stamp)
	out.LocalHermesRow = LocalHermesRow{ID: id, SessionID: next, Timestamp: t}
	return out, e == nil, e
}

// Session totals are never divided among turns. Only an isolated, closed
// request can own a parent total. Reconcile the separate billing ledger
// against every native counter, including the number of calls. Optional
// schema or incomplete evidence leaves usage unallocated.
type HermesOwnedUsage struct {
	Model    string
	Counters [5]int64 // input, read, write, output, reasoning
}

func hermesOwnedUsage(ctx context.Context, tx *sql.Tx, session string, parent *LocalHermesDateMessage, end time.Time) *HermesOwnedUsage {
	if parent != nil {
		var ok int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions s JOIN messages u ON u.id=?2 AND u.session_id=s.id
        WHERE s.id=?1 AND s.parent_session_id IS NULL AND s.rewind_count=0
        AND s.started_at<=u.timestamp AND s.ended_at>=u.timestamp AND s.ended_at<?3
        AND coalesce(s.end_reason,'') NOT LIKE '%compress%'
        AND u.role='user' AND u.display_kind IS NULL AND coalesce(u._compressed_summary,0)=0
        AND NOT EXISTS(SELECT 1 FROM messages z WHERE z.session_id=s.id AND
        ((z.role='user' AND z.id<>u.id) OR z.compacted=1 OR z._compressed_summary=1
        OR z.timestamp>s.ended_at OR (z.role IN ('assistant','tool') AND (z.id<u.id OR z.timestamp<u.timestamp))))
        AND (SELECT count(*) FROM messages z WHERE z.session_id=s.id AND z.role='assistant' AND z.finish_reason='stop')=1
        AND (SELECT z.finish_reason FROM messages z WHERE z.session_id=s.id AND z.role IN ('assistant','tool') ORDER BY z.timestamp DESC,z.id DESC LIMIT 1)='stop'`, session, parent.ID, float64(end.UnixMilli())/1000).Scan(&ok)
		if err != nil || ok != 1 {
			return nil
		}
	}
	// Newer Hermes stores review, title and compression calls in the
	// same billing table but outside the session counters. Only the main
	// stream can corroborate those counters. Older schemas lack task.
	var hasTask bool
	if tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('session_model_usage') WHERE name='task')").Scan(&hasTask) != nil {
		return nil
	}
	filter := ""
	if hasTask {
		filter = " AND b.task=''"
	}
	var v HermesOwnedUsage
	n := &v.Counters
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN count(DISTINCT b.model)=1 AND max(octet_length(b.model))<=128 THEN min(b.model) ELSE '' END,
        s.input_tokens,s.cache_read_tokens,s.cache_write_tokens,s.output_tokens,s.reasoning_tokens
        FROM sessions s JOIN session_model_usage b ON b.session_id=s.id WHERE s.id=?1`+filter+`
        GROUP BY s.id HAVING sum(b.api_call_count)=s.api_call_count AND s.api_call_count>0
        AND sum(b.input_tokens)=s.input_tokens AND sum(b.output_tokens)=s.output_tokens
        AND sum(b.cache_read_tokens)=s.cache_read_tokens AND sum(b.cache_write_tokens)=s.cache_write_tokens
        AND sum(b.reasoning_tokens)=s.reasoning_tokens`, session).Scan(&v.Model, &n[0], &n[1], &n[2], &n[3], &n[4])
	if err != nil {
		return nil
	}
	return &v
}

// A restored user row can precede its physical session by hours. Only use
// its original lifecycle if a unique compression chain proves the handoff.
func hermesOriginal(ctx context.Context, tx *sql.Tx, m LocalHermesDateMessage) (LocalHermesDateMessage, bool, error) {
	for depth := 0; depth < 128; depth++ {
		var parent sql.NullString
		var born float64
		if e := tx.QueryRowContext(ctx, "SELECT started_at,parent_session_id FROM sessions WHERE id=?", m.SessionID).Scan(&born, &parent); e != nil {
			return m, false, e
		}
		if !parent.Valid || parent.String == "" || m.Timestamp.UnixMilli() >= int64(born*1000) {
			return m, true, nil
		}
		if m.MessageUID == "" {
			return m, false, nil
		}
		var count int
		var id sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT count(*),min(u.id) FROM messages u JOIN sessions p ON p.id=u.session_id JOIN messages c ON c.id=?1
 WHERE u.session_id=?2 AND p.end_reason='compression' AND p.created_source='tui' AND p.started_at<?3
 AND u.role='user' AND u.message_uid=c.message_uid AND u.timestamp=c.timestamp
 AND u.display_kind IS c.display_kind AND coalesce(u._compressed_summary,0)=0
 AND (SELECT count(*) FROM sessions WHERE parent_session_id=p.id AND created_source='tui')=1`, m.ID, parent.String, born).Scan(&count, &id)
		if err != nil || count != 1 {
			return m, false, err
		}
		m.ID = id.Int64
		m.SessionID = parent.String
	}
	return m, false, nil
}
