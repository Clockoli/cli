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
	Evidence, Delegation, Child string
	Index                       int
	CompletedMS                 int64
	DurationMS                  *int64
}

// Only matched direct instructions cause a targeted delegation lookup. A
// compression copy cannot own work dispatched in another native session.
func ReadHermesExecutions(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string) ([]HermesExecution, error) {
	return readHermesExecutions(ctx, path, start, end, match, nil)
}

type HermesInterval struct {
	Evidence   string
	Start, End int64
	Partial    bool
}

func ReadHermesWork(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string) ([]HermesExecution, []HermesInterval, error) {
	var spans []HermesInterval
	workers, err := readHermesExecutions(ctx, path, start, end, match, &spans)
	return workers, spans, err
}
func readHermesExecutions(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string, parents *[]HermesInterval) ([]HermesExecution, error) {
	var out []HermesExecution
	err := streamHermesWindow(ctx, path, start, end, true, func([]LocalHermesDateMessage, []LocalHermesSessionRow) error { return nil }, func(tx *sql.Tx, m LocalHermesDateMessage) error {
		ev := match(m)
		if ev == "" {
			return nil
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
			for _, span := range spans {
				span.Evidence = ev
				*parents = append(*parents, span)
			}
		}
		out = append(out, ops...)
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
 AND role='user' AND display_kind IS NULL AND coalesce(_compressed_summary,0)=0),?1)
 FROM messages p WHERE p.id=?2 AND p.session_id=?3`, float64(end.UnixMilli())/1000, m.ID, m.SessionID).Scan(&lo, &hi)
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
		out = append(out, HermesExecution{ev, did.String, child.String, index, completion.UnixMilli(), duration})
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
			out = append(out, HermesInterval{Start: start, End: last, Partial: partial})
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
