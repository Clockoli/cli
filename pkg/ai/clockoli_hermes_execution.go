//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/hermesinput"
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
	Derived                     bool
	Usage                       *HermesOwnedUsage
	Evidence, Delegation, Child string
	Index                       int
	CompletedMS                 int64
	DurationMS                  *int64
}

// Only matched direct instructions cause a targeted delegation lookup. A
// compression copy cannot own work dispatched in another native session.
func ReadHermesExecutions(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string) ([]HermesExecution, error) {
	return readHermesExecutions(ctx, path, start, end, match, nil, nil, nil)
}

type HermesInterval struct {
	Delegated    [][2]int64
	Usage        *HermesOwnedUsage
	SessionID    string
	Model        string
	PrimaryModel string
	Evidence     string
	Start, End   int64
	Partial      bool
	Related      []string
	receipt      bool
	logTurn      bool
}

func ReadHermesWork(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string) ([]HermesExecution, []HermesInterval, error) {
	var spans []HermesInterval
	workers, err := readHermesExecutions(ctx, path, start, end, match, &spans, nil, nil)
	return workers, spans, err
}
func readHermesExecutions(ctx context.Context, path string, start, end time.Time, match func(LocalHermesDateMessage) string, parents *[]HermesInterval, sessions *[]HermesSessionUsage, history io.Reader, primary ...map[string]string) ([]HermesExecution, error) {
	var out []HermesExecution
	direct := map[string]map[int64]string{}
	localOwner := map[string]bool{}
	seen := map[string]bool{}
	charged := map[int64]bool{}
	models := map[string]hermesSessionModel{}
	recordPrimary := func(tx *sql.Tx, m LocalHermesDateMessage, evidence string) {
		if len(primary) == 0 {
			return
		}
		proof, found := models[m.SessionID]
		if !found {
			proof = hermesSessionPrimaryModel(ctx, tx, m.SessionID, end)
			models[m.SessionID] = proof
		}
		if proof.name != "" && m.Timestamp.UnixMilli() <= proof.through {
			primary[0][evidence] = proof.name
		}
	}
	inspect := func(tx *sql.Tx, m LocalHermesDateMessage) error {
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
		recordPrimary(tx, m, ev)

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
			if !restored && !m.DisplayKind.Valid && len(spans) == 1 && !spans[0].Partial &&
				!spans[0].receipt && spans[0].Start == m.Timestamp.UnixMilli() {
				spans[0].logTurn = true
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
	}
	returnWork := func(tx *sql.Tx) error {
		if sessions == nil {
			return nil
		}
		// Only a corroborated delivery from this same native snapshot can
		// extend the direct evidence set. Never interpret a restored copy as input.
		verified, err := hermesinput.Steering(ctx, tx, history, float64(start.UnixMilli())/1000, float64(end.UnixMilli())/1000)
		if err != nil {
			return err
		}
		for _, v := range verified {
			if direct[v.Session][v.Parent] == "" {
				continue
			}
			var interrupted bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE session_id=? AND id>? AND id<? AND (display_kind='failed_turn' OR (display_kind='hidden' AND finish_reason IS NULL)))`, v.Session, v.Parent, v.ID).Scan(&interrupted); err != nil {
				return err
			}
			if interrupted {
				continue
			}
			when, err := localHermesPageTime(v.At)
			if err != nil {
				return err
			}
			m := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: v.ID, SessionID: v.Session, Timestamp: when}, DisplayKind: sql.NullString{String: "steer", Valid: true}}
			m.MessageUID = v.UID
			if match(m) == "" {
				// A UID observation can be indexed on the compression successor.
				// Accept that locator only when it resolves to this exact original.
				var copyID int64
				var child string
				err = tx.QueryRowContext(ctx, `SELECT c.id,c.session_id FROM messages o JOIN sessions s ON s.parent_session_id=o.session_id
 JOIN messages c ON c.session_id=s.id AND c.timestamp=o.timestamp AND c.message_uid=o.message_uid
 WHERE o.id=? AND c.role='user' AND c.display_kind=o.display_kind AND c.content IS o.content
 AND c.timestamp<s.started_at AND s.created_source='tui' AND coalesce(c._compressed_summary,0)=0`, m.ID).Scan(&copyID, &child)
				if err == sql.ErrNoRows {
					continue
				}
				if err != nil {
					return err
				}
				m.ID, m.SessionID = copyID, child
				orig, ok, e := hermesOriginal(ctx, tx, m)
				if e != nil {
					return e
				}
				if !ok || orig.ID != v.ID {
					continue
				}
			}
			if err = inspect(tx, m); err != nil {
				return err
			}
			if direct[v.Session][v.ID] != "" {
				// A later steer can interrupt a process launched by an earlier one.
				var launch int64
				if err := tx.QueryRowContext(ctx, `SELECT max(id) FROM messages WHERE session_id=? AND id>=? AND id<? AND role='user' AND (id=? OR display_kind='steer')`, v.Session, v.Parent, v.ID, v.Parent).Scan(&launch); err != nil {
					return err
				}
				owner := direct[v.Session][launch]
				if owner == "" {
					continue
				}
				active := direct[v.Session][v.ID]
				targets := map[string]bool{v.Session: true}
				for _, span := range *parents {
					if span.Evidence == active {
						targets[span.SessionID] = true
					}
				}
				for target := range targets {
					if err = steeredProcessReceipts(ctx, tx, v.Session, target, launch, v.ID, owner, active, out, end, parents); err != nil {
						return err
					}
				}
			}
		}
		// Workers already running at a redirection keep their dispatch owner.
		// Remove their measured intervals from every continuation of that turn.
		groups := map[string][]string{}
		for _, v := range verified {
			prior, current := direct[v.Session][v.Parent], direct[v.Session][v.ID]
			if prior != "" && current != "" {
				groups[prior] = append(groups[prior], current)
			}
		}
		for prior, group := range groups {
			group = append(group, prior)
			for j, part := range *parents {
				for _, ev := range group {
					if part.Evidence == ev {
						(*parents)[j].Related = group
						break
					}
				}
			}
		}
		var legacy bool
		if err := tx.QueryRowContext(ctx, "SELECT count(*)=3 FROM pragma_table_info('sessions') WHERE name in ('created_source','source','parent_session_id')").Scan(&legacy); err != nil {
			return err
		}
		if legacy {
			var hasTools bool
			if err := tx.QueryRowContext(ctx, "SELECT count(*)=3 FROM pragma_table_info('messages') WHERE name in ('tool_calls','tool_call_id','tool_name')").Scan(&hasTools); err != nil {
				return err
			}
			legacy = hasTools
		}
		if legacy {
			if err := legacyDelegates(ctx, tx, *parents); err != nil {
				return err
			}
		}
		bySession := map[string][]HermesInterval{}
		for sid := range direct {
			bySession[sid] = nil
		}
		for _, v := range *parents {
			bySession[v.SessionID] = append(bySession[v.SessionID], v)
		}
		for sid := range bySession {
			v, err := hermesSessionUsage(ctx, tx, sid, start, end, direct, bySession[sid])
			if err != nil {
				return err
			}
			if v == nil {
				v, err = hermesAnchoredUsage(ctx, tx, sid, start, end, direct[sid], bySession[sid])
				if err != nil {
					return err
				}
			}
			if v != nil {
				v.CompressionOnly = !localOwner[sid]
				*sessions = append(*sessions, *v)
			}
		}
		return nil
	}
	err := streamHermesWindow(ctx, path, start, end, true, func([]LocalHermesDateMessage, []LocalHermesSessionRow) error { return nil }, inspect, returnWork)
	if err != nil {
		return nil, err
	}
	if parents != nil {
		applyHermesTurnModels(ctx, path, *parents)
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
 AND role='user' `+hermesOriginalRows(ctx, tx)+` AND (?4 OR display_kind='steer' OR (display_kind IS NULL AND coalesce(_compressed_summary,0)=0 AND NOT (`+hermesInternalResume+`)))),?1)
 FROM messages p WHERE p.id=?2 AND p.session_id=?3`, float64(end.UnixMilli())/1000, m.ID, m.SessionID, m.DisplayKind.String == "async_delegation_complete").Scan(&lo, &hi)
	if e != nil {
		return nil, e
	}
	hi = min(hi, float64(end.UnixMilli())/1000)
	q := `WITH dispatch AS MATERIALIZED (
 SELECT CASE WHEN octet_length(content)<=65536 AND json_valid(content) THEN content END AS data
 FROM messages WHERE session_id=? AND timestamp>=? AND timestamp<? AND role='tool' AND tool_name='delegate_task' AND tool_call_id IS NOT NULL ` + hermesOriginalRows(ctx, tx) + `)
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
		derived := duration == nil
		if duration == nil {
			duration = hermesWorkerLifecycle(ctx, tx, child.String, started.Float64, ended.Float64)
		}
		if duration != nil && float64(*duration) > math.Ceil((ended.Float64-started.Float64)*1000)+1000 {
			duration = nil
		}
		out = append(out, HermesExecution{Derived: derived && duration != nil, Evidence: ev, Delegation: did.String, Child: child.String, Index: index, CompletedMS: completion.UnixMilli(), DurationMS: duration})
	}
	return out, rows.Err()
}

var hermesResume = regexp.MustCompile(`^\[ASYNC DELEGATION BATCH COMPLETE — ([a-zA-Z0-9_-]{1,128})\]`)

// Attribute the runtime of a parent interval only when the native session
// model is corroborated by every recorded main-stream model call. Auxiliary
// calls and delegated sessions do not describe the parent's runtime.
type hermesSessionModel struct {
	name    string
	through int64
}

// Use a stable native session configuration only when every recorded main call
// agrees with it. In an open session, require a billing update through the
// instruction so a later session setting cannot label an unobserved turn.
func hermesSessionPrimaryModel(ctx context.Context, tx *sql.Tx, session string, end time.Time) hermesSessionModel {
	var model hermesSessionModel
	var supported bool
	if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM pragma_table_info('sessions') WHERE name IN ('model','api_call_count','ended_at'))=3
 AND (SELECT count(*) FROM pragma_table_info('session_model_usage') WHERE name IN ('session_id','task','api_call_count','model','last_seen'))=5`).Scan(&supported); err != nil || !supported {
		return model
	}
	if err := tx.QueryRowContext(ctx, `SELECT s.model, CAST(coalesce(s.ended_at,max(u.last_seen))*1000 AS INTEGER)
 FROM sessions s JOIN session_model_usage u ON u.session_id=s.id AND u.task='' AND u.api_call_count>0
 WHERE s.id=? AND s.model<>''
 GROUP BY s.id HAVING min(u.model)=s.model AND max(u.model)=s.model
 AND count(*)=count(u.model) AND sum(u.api_call_count)=s.api_call_count
 AND (s.ended_at IS NOT NULL OR count(*)=count(u.last_seen))
 AND coalesce(s.ended_at,max(u.last_seen))<?`, session,
		float64(end.UnixMilli())/1000).Scan(&model.name, &model.through); err != nil {
		return hermesSessionModel{}
	}
	return model
}

func hermesParentModel(ctx context.Context, tx *sql.Tx, session string) (string, error) {
	var supported bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('sessions') WHERE name='model')
 AND (SELECT count(*) FROM pragma_table_info('session_model_usage') WHERE name IN ('session_id','task','api_call_count','model'))=4`).Scan(&supported); err != nil || !supported {
		return "", err
	}
	var model string
	err := tx.QueryRowContext(ctx, `SELECT s.model FROM sessions s
 JOIN session_model_usage u ON u.session_id=s.id AND u.task='' AND u.api_call_count>0
 WHERE s.id=? AND s.model<>'' AND octet_length(s.model)<=128
 GROUP BY s.id HAVING count(*)=count(u.model) AND min(u.model)=s.model AND max(u.model)=s.model`, session).Scan(&model)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return model, err
}

// Read only lifecycle metadata in the direct request's own session. A stop
// closes the interval even when the TUI remains open. Only a native receipt
// for an owned delegation can reopen it. No tool body is needed here.
func hermesParent(ctx context.Context, tx *sql.Tx, m LocalHermesDateMessage, end time.Time, owned map[string]bool) ([]HermesInterval, error) {
	var supported int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('messages') WHERE name='finish_reason'").Scan(&supported); err != nil || supported == 0 {
		return nil, err
	}
	model, err := hermesParentModel(ctx, tx, m.SessionID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,role,timestamp,coalesce(display_kind,''),coalesce(finish_reason,''),coalesce(tool_name,''),
 CASE WHEN role='user' AND display_kind IN ('async_delegation_complete','process_complete') THEN substr(content,1,180) ELSE '' END
 FROM messages WHERE session_id=?1 AND timestamp>=(SELECT timestamp FROM messages WHERE id=?2)
 AND id>?2 AND timestamp<?3 `+hermesOriginalRows(ctx, tx)+` ORDER BY timestamp,id`, m.SessionID, m.ID, float64(end.UnixMilli())/1000)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HermesInterval
	start, last := m.Timestamp.UnixMilli(), m.Timestamp.UnixMilli()
	// A steer is a boundary, not a new turn start. Require subsequent
	// native work before opening a continuation, even for a linked steer.
	awaitingWork := m.DisplayKind.String == "steer"
	if awaitingWork {
		start = 0
	}
	closePart := func(partial bool) {
		if start > 0 && last > start {
			out = append(out, HermesInterval{SessionID: m.SessionID, Model: model, Start: start, End: last, Partial: partial})
		}
		start = 0
	}
	for rows.Next() {
		var role, display, finish, tool string
		var note sql.NullString
		var ts float64
		var id int64
		if err = rows.Scan(&id, &role, &ts, &display, &finish, &tool, &note); err != nil {
			return nil, err
		}
		t, e := localHermesPageTime(ts)
		if e != nil {
			return nil, e
		}
		ms := t.UnixMilli()
		if awaitingWork {
			if role != "assistant" && role != "tool" || display == "failed_turn" || display == "hidden" || finish == "stop" || tool == "clarify" || tool == "ask_user" {
				break
			}
			start, last = ms, ms
			awaitingWork = false
		}
		if role == "user" {
			if display == "" && (hermesRetry(ctx, tx, id) || (start != 0 && hermesRestated(ctx, tx, id))) {
				continue
			}
			closePart(true)
			if display == "process_complete" {
				// A receipt from an earlier request is not our work. Stay
				// paused until a verified receipt or the next real user.
				if hermesProcessOwned(ctx, tx, m, id, note.String) {
					start, last = ms, ms
				}
				continue
			}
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
		if role == "assistant" && (display == "hidden" && finish == "" || display == "failed_turn") {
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
	fork, err := hermesinput.ExplicitForkSQL(ctx, tx, "c.")
	if err != nil {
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
 AND NOT (`+fork+`)
 AND NOT EXISTS(SELECT 1 FROM messages WHERE session_id=?1 AND role='user'
 AND (display_kind IS NULL OR display_kind='steer') AND coalesce(_compressed_summary,0)=0 AND NOT (`+hermesInternalResume+`)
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
				if len(parts) > 0 && parts[0].Start == resume.Timestamp.UnixMilli() {
					if bridge, ok := hermesCompressionInterval(ctx, tx, m, resume); ok {
						spans = append(spans, bridge)
					}
				}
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
// Separate native billing evidence is required to count compression time.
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
 AND ((marker.role='user' AND ((SELECT count(*) FROM messages WHERE session_id=?3 AND _compressed_summary=1 AND timestamp>=?4)=1 OR (marker.timestamp<?4+1 AND (SELECT count(*) FROM messages WHERE session_id=?3 AND _compressed_summary=1 AND timestamp>=?4 AND timestamp<?4+1)=1)))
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
		// Older carried summaries retain a pre-birth timestamp. Require
		// the same last tool result AND an independently billed handoff.
		return hermesCarriedTool(ctx, tx, m, next, born)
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
	ByModel  map[string][5]int64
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
	// The session totals above must reconcile before any billing breakdown
	// can be used. Read it in the same native snapshot and exclude auxiliary calls.
	if v.Model == "" {
		rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN octet_length(b.model)<=128 THEN b.model ELSE '' END,
 sum(b.input_tokens),sum(b.cache_read_tokens),
 sum(b.cache_write_tokens),sum(b.output_tokens),sum(b.reasoning_tokens)
 FROM session_model_usage b WHERE b.session_id=?1 AND b.api_call_count>0`+filter+` GROUP BY 1`, session)
		if err != nil {
			return &v
		}
		defer rows.Close()
		models := map[string][5]int64{}
		for rows.Next() {
			var model string
			var n [5]int64
			if rows.Scan(&model, &n[0], &n[1], &n[2], &n[3], &n[4]) != nil || len(models) >= 128 {
				return &v
			}
			models[model] = n
		}
		if rows.Err() == nil && len(models) > 0 {
			v.ByModel = models
		}
	}
	return &v
}

// A restored user row can precede its physical session by hours. Only use
// its original lifecycle if a unique compression chain proves the handoff.
func hermesOriginal(ctx context.Context, tx *sql.Tx, m LocalHermesDateMessage) (LocalHermesDateMessage, bool, error) {
	fork, err := hermesinput.ExplicitForkSQL(ctx, tx, "c.")
	if err != nil {
		return m, false, err
	}
	for depth := 0; depth < 128; depth++ {
		var parent sql.NullString
		var born float64
		var explicit bool
		if e := tx.QueryRowContext(ctx, "SELECT started_at,parent_session_id,"+fork+" FROM sessions c WHERE id=?", m.SessionID).Scan(&born, &parent, &explicit); e != nil {
			return m, false, e
		}
		if !parent.Valid || parent.String == "" || m.Timestamp.UnixMilli() >= int64(born*1000) {
			return m, true, nil
		}
		if m.MessageUID == "" || explicit {
			return m, false, nil
		}
		var count int
		var id sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT count(*),min(u.id) FROM messages u JOIN sessions p ON p.id=u.session_id JOIN messages c ON c.id=?1
 WHERE u.session_id=?2 AND p.end_reason='compression' AND p.created_source='tui' AND p.started_at<?3
 AND u.role='user' AND u.message_uid=c.message_uid AND u.timestamp=c.timestamp
 AND u.display_kind IS c.display_kind AND u.content IS c.content AND coalesce(u._compressed_summary,0)=0
 AND (SELECT count(*) FROM sessions c WHERE c.parent_session_id=p.id AND c.created_source='tui' AND NOT (`+fork+`))=1`, m.ID, parent.String, born).Scan(&count, &id)
		if err != nil || count != 1 {
			return m, false, err
		}
		m.ID = id.Int64
		m.SessionID = parent.String
	}
	return m, false, nil
}

// A single-use subagent can supply a derived lifecycle interval only
// when its sole request and terminal response corroborate launch and
// close within timestamp resolution. Never apply to a TUI session.
func hermesWorkerLifecycle(ctx context.Context, tx *sql.Tx, sid string, start, end float64) *int64 {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)>1 AND sum(role='user')=1
 AND abs(min(timestamp)-?2)<1 AND min(timestamp)=min(CASE WHEN role='user' THEN timestamp END)
 AND sum(CASE WHEN role='assistant' AND finish_reason='stop' THEN 1 ELSE 0 END)=1
 AND max(timestamp)=max(CASE WHEN role='assistant' AND finish_reason='stop' THEN timestamp END)
 AND ?3>=max(timestamp) AND ?3-max(timestamp)<1
 AND count(*) FILTER(WHERE tool_name IN ('ask_user','clarify') OR display_kind IS NOT NULL
 OR _compressed_summary=1 OR compacted=1)=0
 FROM messages WHERE session_id=?1`, sid, start, end).Scan(&ok)
	if err != nil || !ok {
		return nil
	}
	lo, e := localHermesPageTime(start)
	hi, e2 := localHermesPageTime(end)
	if e != nil || e2 != nil || !lo.Before(hi) {
		return nil
	}
	ms := hi.UnixMilli() - lo.UnixMilli()
	return &ms
}

// Compaction can replay the same native event inside one physical session.
// An equal timestamp or equal text alone is not an identity.
func hermesOriginalRows(ctx context.Context, tx *sql.Tx) string {
	var uid bool
	if tx.QueryRowContext(ctx, "SELECT count(*)=2 FROM pragma_table_info('messages') WHERE name in ('message_uid','content')").Scan(&uid) != nil || !uid {
		return ""
	}
	return ` AND NOT EXISTS(SELECT 1 FROM messages prior WHERE prior.session_id=messages.session_id
 AND prior.timestamp=messages.timestamp AND prior.role=messages.role AND prior.id<messages.id
 AND prior.display_kind IS messages.display_kind AND prior.message_uid=messages.message_uid AND prior.message_uid<>'' AND prior.content IS messages.content) `
}

// Verify the terminal dispatch instead of trusting a pasted notification.
// A process started by another request cannot reopen this interval.
var hermesProcess = regexp.MustCompile(`^\[IMPORTANT: Background process (proc_[a-zA-Z0-9_-]+) `)

func hermesProcessOwned(ctx context.Context, tx *sql.Tx, m LocalHermesDateMessage, id int64, note string) bool {
	hit := hermesProcess.FindStringSubmatch(note)
	if len(hit) != 2 {
		return false
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM messages WHERE session_id=? AND id>? AND id<? AND role='tool'
 AND tool_name='terminal' AND tool_call_id<>'' AND timestamp>=(SELECT timestamp FROM messages WHERE id=?)
 AND timestamp<=(SELECT timestamp FROM messages WHERE id=?)
 AND CASE WHEN octet_length(content)<=65536 AND json_valid(content) THEN
 json_extract(content,'$.session_id')=? AND json_extract(content,'$.notify_on_complete')=1
 AND json_extract(content,'$.exit_code')=0 END`, m.SessionID, m.ID, id, m.ID, id, hit[1]).Scan(&count)
	return err == nil && count == 1
}

func hermesRetry(ctx context.Context, tx *sql.Tx, id int64) bool {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT content='[System: Your previous response contained only internal reasoning and never produced a visible answer or tool call. Do not keep thinking. Produce your final answer as plain text now (or make the tool call you were planning).]'
 AND (SELECT role='assistant' AND finish_reason='incomplete' AND coalesce(content,'')=''
 FROM messages prev WHERE prev.session_id=messages.session_id AND prev.id<messages.id
 AND prev.timestamp<=messages.timestamp ORDER BY prev.timestamp DESC,prev.id DESC LIMIT 1)
 FROM messages WHERE id=? AND role='user' AND display_kind IS NULL`, id).Scan(&ok)
	return err == nil && ok
}

// A restatement after native compression reuses the original UID. Require
// the exact original body, lineage and the actual compression marker.
func hermesRestated(ctx context.Context, tx *sql.Tx, id int64) bool {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages r JOIN sessions s ON s.id=r.session_id
 JOIN sessions p ON p.id=s.parent_session_id JOIN messages orig ON orig.session_id=p.id
 WHERE r.id=? AND r.role='user' AND r.display_kind IS NULL AND r.message_uid<>'' AND p.end_reason='compression'
 AND orig.message_uid=r.message_uid AND orig.role='user' AND orig.display_kind IS NULL
 AND orig.timestamp<s.started_at AND r.timestamp>=s.started_at AND r.timestamp<s.started_at+1
 AND r.content='[STILL IN PROGRESS — this is the active request, restated after the compaction boundary because it was not finished yet. Continue it; do not start over.]'||char(10)||orig.content
 AND EXISTS(SELECT 1 FROM messages m WHERE m.session_id=s.id AND m._compressed_summary=1 AND m.timestamp>=s.started_at AND m.timestamp<=r.timestamp)
 AND NOT EXISTS(SELECT 1 FROM messages later WHERE later.session_id=p.id AND later.role='user' AND later.timestamp>orig.timestamp AND later.display_kind IS NULL))`, id).Scan(&ok)
	return err == nil && ok
}

// Only bridge a live tool handoff with a native compression receipt at
// the boundary. Never bridge a stop, clarification or a waiting worker.
// The receipt proves continuity, not additional chargeable model tokens.
func hermesCompressionInterval(ctx context.Context, tx *sql.Tx, m, resume LocalHermesDateMessage) (HermesInterval, bool) {
	var part HermesInterval
	var tail float64
	var model sql.NullString
	at := float64(resume.Timestamp.UnixMilli()) / 1000
	err := tx.QueryRowContext(ctx, `WITH tail AS (SELECT timestamp,role,tool_name FROM messages WHERE session_id=?1
 ORDER BY timestamp DESC,id DESC LIMIT 1)
 SELECT t.timestamp, CASE WHEN count(*)=count(u.model) AND count(DISTINCT u.model)=1
   AND max(octet_length(u.model))<=128 THEN min(u.model) END
 FROM tail t JOIN sessions p ON p.id=?1
 JOIN session_model_usage u ON u.session_id=p.id AND u.task='compression' AND u.api_call_count>0
 WHERE t.role='tool' AND t.tool_name NOT IN ('clarify','ask_user') AND t.timestamp<?2
 AND p.end_reason='compression' AND abs(p.ended_at-?2)<1
 AND ((u.first_seen BETWEEN t.timestamp AND ?2+1 AND abs(u.first_seen-?2)<1)
 OR (u.last_seen BETWEEN t.timestamp AND ?2+1 AND abs(u.last_seen-?2)<1))
 GROUP BY t.timestamp`, m.SessionID, at).Scan(&tail, &model)
	if err != nil {
		return part, false
	}
	lo, e := localHermesPageTime(tail)
	part = HermesInterval{SessionID: m.SessionID, Model: model.String, Start: lo.UnixMilli(), End: resume.Timestamp.UnixMilli(), Partial: true}
	return part, e == nil && part.Start >= m.Timestamp.UnixMilli() && part.Start < part.End
}

func hermesCarriedTool(ctx context.Context, tx *sql.Tx, m LocalHermesDateMessage, next string, born float64) (LocalHermesDateMessage, bool, error) {
	var resume LocalHermesDateMessage
	var id int64
	err := tx.QueryRowContext(ctx, `WITH tail AS (SELECT * FROM messages WHERE session_id=?1 ORDER BY timestamp DESC,id DESC LIMIT 1)
 SELECT c.id FROM tail t JOIN messages c ON c.session_id=?2 AND c.timestamp=t.timestamp
 AND c.message_uid=t.message_uid AND t.message_uid<>'' AND t.tool_call_id=c.tool_call_id
 AND t.tool_call_id<>'' AND t.tool_name=c.tool_name AND t.role='tool' AND c.role='tool'
 WHERE t.id>?3 AND t.timestamp<?4 AND NOT EXISTS(SELECT 1 FROM messages later WHERE later.session_id=?2 AND later.id>c.id AND later.timestamp<?4)
 AND EXISTS(SELECT 1 FROM messages s JOIN messages prior ON prior.session_id=?1 AND prior.message_uid=s.message_uid
 WHERE s.session_id=?2 AND s._compressed_summary=1 AND s.timestamp=prior.timestamp AND s.timestamp<?4 AND s.id<c.id)
 AND NOT EXISTS(SELECT 1 FROM messages s WHERE s.session_id=?2 AND s._compressed_summary=1 AND s.timestamp>=?4)`, m.SessionID, next, m.ID, born).Scan(&id)
	if err == sql.ErrNoRows {
		return resume, false, nil
	}
	if err != nil {
		return resume, false, err
	}
	t, e := localHermesPageTime(born)
	resume.LocalHermesRow = LocalHermesRow{ID: id, SessionID: next, Timestamp: t}
	_, ok := hermesCompressionInterval(ctx, tx, m, resume)
	return resume, ok, e
}

// A terminal tool can yield just before a steer and report back even
// after a later request. Keep the continuation with the original launcher.
// A receipt is not an instruction. Require a unique native dispatch and
// an otherwise uncovered, bounded response before accepting any time.
func steeredProcessReceipts(ctx context.Context, tx *sql.Tx, sid, target string, parent, steer int64, owner, active string, work []HermesExecution, end time.Time, spans *[]HermesInterval) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,timestamp,substr(content,1,180),display_kind FROM messages
 WHERE session_id=?1 AND id>?2 AND timestamp>=(SELECT timestamp FROM messages WHERE id=?2) AND timestamp<?3 AND role='user' AND display_kind IN ('process_complete','async_delegation_complete')
 AND coalesce(_compressed_summary,0)=0 `+hermesOriginalRows(ctx, tx)+` ORDER BY timestamp,id`, target, steer, float64(end.UnixMilli())/1000)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var ts float64
		var note sql.NullString
		var kind string
		if err = rows.Scan(&id, &ts, &note, &kind); err != nil {
			return err
		}
		when, e := localHermesPageTime(ts)
		if e != nil {
			return e
		}
		recipient := owner
		if kind == "async_delegation_complete" {
			if target == sid {
				continue
			}
			hit := hermesResume.FindStringSubmatch(note.String)
			if len(hit) != 2 {
				continue
			}
			recipient = ""
			for _, op := range work {
				if op.Delegation != hit[1] {
					continue
				}
				if (op.Evidence != owner && op.Evidence != active) || op.CompletedMS > when.UnixMilli() || (recipient != "" && recipient != op.Evidence) {
					recipient = ""
					break
				}
				recipient = op.Evidence
			}
			if recipient == "" {
				continue
			}
			var intervening bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages u JOIN sessions s ON s.id=u.session_id WHERE s.id=? AND u.timestamp>=s.started_at AND u.id<? AND u.role='user' AND coalesce(u._compressed_summary,0)=0 AND coalesce(u.display_kind,'') NOT IN ('process_complete','async_delegation_complete'))`, target, id).Scan(&intervening); err != nil {
				return err
			}
			if intervening {
				continue
			}
		} else {
			hit := hermesProcess.FindStringSubmatch(note.String)
			if len(hit) != 2 {
				continue
			}
			var ok bool
			err = tx.QueryRowContext(ctx, `SELECT count(*)=1 AND coalesce(max(id>?2 AND id<?3 AND
 timestamp>=(SELECT timestamp FROM messages WHERE id=?2) AND timestamp<=(SELECT timestamp FROM messages WHERE id=?3)
 AND json_extract(content,'$.notify_on_complete')=1 AND json_extract(content,'$.status')='yielded_to_background'
 AND json_type(content,'$.exit_code')='null'
 AND NOT EXISTS(SELECT 1 FROM messages prior WHERE prior.session_id=?1 AND prior.id>?3 AND prior.id<?5 AND prior.role='user' AND prior.display_kind='process_complete' AND instr(prior.content,'Background process '||?4||' ')>0)
 AND NOT EXISTS(SELECT 1 FROM messages u WHERE u.session_id=?1 AND u.id>?2 AND u.id<messages.id AND u.role='user')),0)
 FROM messages WHERE session_id=?1 AND role='tool' AND tool_name='terminal' AND tool_call_id<>'' AND
 CASE WHEN octet_length(content)<=65536 AND json_valid(content) THEN json_extract(content,'$.session_id')=?4 END `+hermesOriginalRows(ctx, tx), sid, parent, steer, hit[1], id).Scan(&ok)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			// A continuation in a successor must also carry the exact tool
			// dispatch, and cannot cross another direct delivery.
			if target != sid {
				err = tx.QueryRowContext(ctx, `SELECT count(*)=1 FROM messages o JOIN messages c ON c.message_uid=o.message_uid
 AND c.timestamp=o.timestamp AND c.content=o.content AND c.tool_call_id=o.tool_call_id
 JOIN sessions s ON s.id=c.session_id AND s.parent_session_id=o.session_id
 WHERE o.session_id=? AND c.session_id=? AND o.role='tool' AND c.role='tool'
 AND o.tool_name='terminal' AND o.message_uid<>'' AND c.timestamp<s.started_at AND ? >=s.started_at
 AND CASE WHEN octet_length(o.content)<=65536 AND json_valid(o.content) THEN json_extract(o.content,'$.session_id')=? END
 AND NOT EXISTS(SELECT 1 FROM messages u WHERE u.session_id=s.id AND u.timestamp>=s.started_at AND u.id<? AND u.role='user' AND coalesce(u._compressed_summary,0)=0)`, sid, target, ts, hit[1], id).Scan(&ok)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
			}
		}
		m := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: id, SessionID: target, Timestamp: when}, DisplayKind: sql.NullString{Valid: true, String: kind}}
		parts, e := hermesParent(ctx, tx, m, end, nil)
		if e != nil {
			return e
		}
		for _, part := range parts {
			if part.Partial {
				break
			}
			part.Evidence = recipient
			part.receipt = true
			ok := true
			for _, span := range *spans {
				if span.SessionID == target && span.Start < part.End && part.Start < span.End {
					ok = false
					break
				}
			}
			if !ok {
				break
			}
			*spans = append(*spans, part)
		}
	}
	return rows.Err()
}

// Legacy foreground delegates used CLI sessions. Only subtract an already
// measured child with a unique full goal, matching dispatch and terminal
// receipt inside the parent. Never create links or bill the receipt again.
func legacyDelegates(ctx context.Context, tx *sql.Tx, spans []HermesInterval) error {
	for j, child := range spans {
		if child.Partial || child.Start >= child.End {
			continue
		}
		var parent sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT parent_session_id FROM sessions WHERE id=? AND source='cli' AND created_source IS NULL", child.SessionID).Scan(&parent); err != nil && err != sql.ErrNoRows {
			return err
		}
		if !parent.Valid {
			continue
		}
		for i, p := range spans {
			if i == j || p.SessionID != parent.String || p.Start > child.Start || p.End < child.End || p.Evidence == child.Evidence {
				continue
			}
			var hits int
			err := tx.QueryRowContext(ctx, `WITH calls AS (
 SELECT json_extract(x.value,'$.function.arguments') args, t.content result FROM messages t JOIN messages a ON a.session_id=t.session_id AND a.role='assistant' AND a.id<t.id,
 json_each(CASE WHEN json_valid(a.tool_calls) THEN a.tool_calls END) x
 WHERE t.session_id=?1 AND t.role='tool' AND t.tool_name='delegate_task' AND t.timestamp>=?2 AND t.timestamp<?3
 AND json_valid(t.content) AND json_extract(x.value,'$.function.name')='delegate_task'
 AND coalesce(json_extract(x.value,'$.call_id'),json_extract(x.value,'$.id'))=t.tool_call_id),
 goals AS (SELECT g.key idx,json_extract(g.value,'$.goal') goal,result FROM calls,
 json_each(CASE WHEN json_valid(args) THEN coalesce(json_extract(args,'$.tasks'),json_array(json(args))) END) g)
 SELECT count(*) FROM goals g, json_each(g.result,'$.results') r
 WHERE json_extract(r.value,'$.status')='completed' AND json_extract(r.value,'$.task_index')=g.idx
 AND (SELECT count(*)=1 AND min(session_id)=?4 FROM messages u JOIN sessions s ON s.id=u.session_id WHERE s.parent_session_id=?1 AND u.role='user' AND u.content=g.goal)
 AND (SELECT count(*) FROM messages WHERE session_id=?4 AND role='user')=1`, p.SessionID, float64(child.End)/1000, float64(p.End+1)/1000, child.SessionID).Scan(&hits)
			if err != nil {
				return err
			}
			if hits == 1 {
				spans[i].Delegated = append(spans[i].Delegated, [2]int64{child.Start, child.End})
			}
		}
	}
	return nil
}
