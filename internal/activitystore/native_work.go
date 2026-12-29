//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strconv"

	"github.com/Clockoli/cli/internal/agentrecord"
)

// A link must still belong to the active publication, source revision and
// catalog. A timer's interval is never a gate on legitimate agent work.
const currentWorkLinks = `SELECT DISTINCT d.scope_id,d.source_id,d.source_generation,d.evidence_id,l.task_id,o.session_id,o.turn_id,o.timestamp_ms,s.harness` + linkOwnership + verifiedWorkCursor + linkCatalog
const linkOwnership = `
 FROM reconciliation_links l JOIN reconciliation_decisions d ON d.id=l.decision_id
 JOIN reconciliation_publications p ON p.scope_id=d.scope_id AND p.source_id=d.source_id AND p.evidence_id=d.evidence_id
 AND p.algorithm_version=d.algorithm_version AND p.model_id=d.model_id AND p.prompt_version=d.prompt_version
 AND p.context_id=d.context_id AND p.candidate_set_id=d.candidate_set_id AND p.retired=0
 AND NOT EXISTS(SELECT 1 FROM reconciliation_active_engines a WHERE a.scope_id=d.scope_id AND a.evidence_id=d.evidence_id
   AND (a.algorithm_version<>d.algorithm_version OR a.model_id<>d.model_id OR a.prompt_version<>d.prompt_version))
 JOIN sources s ON s.source_id=d.source_id AND s.status='complete' AND s.generation=d.source_generation
 AND s.source_identity=d.source_identity`
const exactLinkSource = ` AND s.fingerprint=d.source_fingerprint AND s.offset=d.source_offset AND s.source_size=d.source_size`
const verifiedWorkCursor = ` AND ((s.fingerprint=d.source_fingerprint AND s.offset=d.source_offset AND s.source_size=d.source_size)
 OR (s.harness IN ('codex','claude') AND s.type='jsonl' AND s.offset=s.source_size AND s.offset>d.source_offset
     AND EXISTS (SELECT 1 FROM codex_append_proofs a WHERE a.decision_id=d.id
          AND a.fingerprint=s.fingerprint AND a.size=s.offset)))`
const linkCatalog = `
 JOIN observations o ON o.id=d.evidence_id AND o.source_id=s.source_id
 JOIN attribution_tasks t ON t.id=l.task_id AND t.revision=l.task_revision
 JOIN attribution_tasks original ON original.id=d.task_id AND original.revision=d.task_revision
 JOIN time_scopes sc ON sc.id=d.scope_id AND sc.last_completeness='complete'
 AND (sc.revision=d.scope_revision OR (d.algorithm_version='strategy-d' AND sc.revision>d.scope_revision))
 WHERE d.outcome='linked' AND o.role='user'
 AND EXISTS(SELECT 1 FROM ` + authorizedTaskIDs + ` te WHERE te.scope_id=d.scope_id AND te.task_id=l.task_id)
 AND NOT EXISTS(SELECT 1 FROM manual_decisions m WHERE m.obs_id=o.id AND
 ((m.action='reject' AND m.task_id=l.task_id) OR (m.action='confirm' AND m.task_id<>l.task_id)))`

func modelName(raw string) string {
	if agentrecord.ValidModel(raw) {
		return raw
	}
	return ""
}

type HermesProof struct {
	Model    string
	Counters [5]int64
	ByModel  map[string][5]int64
}

// Compare the execution reader's snapshot with the exact row already
// collected. A concurrent counter change leaves the proof unusable.
func bindHermesUsage(ctx context.Context, tx *sql.Tx, id, session string, p *HermesProof) (string, error) {
	if p == nil {
		return "", nil
	}
	var usage string
	n := p.Counters
	err := tx.QueryRowContext(ctx, `UPDATE usage_events SET model=? WHERE source_id=? AND session_id=?
    AND scope_kind='session' AND semantics='cumulative'
    AND input_tokens=? AND cached_tokens=? AND cache_write_tokens=? AND output_tokens=? AND reasoning_tokens=?
    AND (SELECT count(*) FROM usage_events WHERE source_id=? AND session_id=? AND scope_kind='session')=1 RETURNING id`,
		modelName(p.Model), id, session, n[0], n[1], n[2], n[3], n[4], id, session).Scan(&usage)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return usage, err
}

type NativeExecution struct {
	Derived                           bool
	Proof                             *HermesProof
	Evidence, Operation, Child, Usage string
	CompletedMS                       int64
	DurationMS                        *int64
}

func (s *Store) LinkedRequests(ctx context.Context, source string, generation, lo, hi int64) (map[string]string, error) {
	rows, e := s.db.QueryContext(ctx, `SELECT evidence_id,session_id FROM (`+currentWorkLinks+`) WHERE source_id=? AND source_generation=? AND timestamp_ms>=? AND timestamp_ms<?`, source, generation, lo, hi)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var ev, sid string
		if e = rows.Scan(&ev, &sid); e != nil {
			return nil, e
		}
		out[ev] = sid
	}
	return out, rows.Err()
}

// LinkedJSONLSources bounds the resource-only pass to sources that can
// currently add measurements. It uses the same proof and scope gates as export.
func (s *Store) LinkedJSONLSources(ctx context.Context, harness string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT source_id FROM (`+currentWorkLinks+`) WHERE harness=?`, harness)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// Only replace operations of verified requests. Lost short-lived runner
// logs do not erase measurements already saved for the same generation.
func (s *Store) SaveExecutions(ctx context.Context, id string, generation int64, requests map[string]string, ops []NativeExecution) error {
	if len(requests) == 0 && len(ops) == 0 {
		return nil
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var current int64
	if e = tx.QueryRowContext(ctx, "SELECT generation FROM sources WHERE source_id=? AND status='complete' AND harness='hermes'", id).Scan(&current); e != nil || current != generation {
		return ErrConflict
	}
	// A changed dispatch can disappear without changing the tool row ID.
	// Retire only operations disproved by this reread, never other dates.
	keep := map[string]NativeExecution{}
	for _, op := range ops {
		if requests[op.Evidence] == "" {
			return ErrConflict
		}
		keep[op.Operation] = op
	}
	for evidence := range requests {
		rows, e := tx.QueryContext(ctx, "SELECT operation_id,child_session_id,usage_id,completed_ms FROM native_executions WHERE source_id=? AND evidence_id=?", id, evidence)
		if e != nil {
			return e
		}
		var stale []string
		for rows.Next() {
			var op, child, usage string
			var end int64
			if e = rows.Scan(&op, &child, &usage, &end); e != nil {
				rows.Close()
				return e
			}
			if v, ok := keep[op]; !ok || v.Evidence != evidence || v.Child != child || v.Usage != usage || v.CompletedMS != end {
				stale = append(stale, op)
			}
		}
		if e = rows.Err(); e != nil {
			rows.Close()
			return e
		}
		rows.Close()
		for _, op := range stale {
			if _, e = tx.ExecContext(ctx, "DELETE FROM native_executions WHERE source_id=? AND operation_id=?", id, op); e != nil {
				return e
			}
		}
	}
	for _, op := range ops {
		if !digest(op.Evidence) || !digest(op.Operation) || !digest(op.Child) || !digest(op.Usage) || op.CompletedMS <= 0 || op.DurationMS != nil && *op.DurationMS < 0 {
			return ErrConflict
		}
		if _, e = bindHermesUsage(ctx, tx, id, op.Child, op.Proof); e != nil {
			return e
		}
		r, e := tx.ExecContext(ctx, `INSERT INTO native_executions(source_id,source_generation,evidence_id,operation_id,child_session_id,usage_id,completed_ms,duration_ms,derived)
 SELECT ?,?,?,?,?,?,?,?,? WHERE EXISTS(SELECT 1 FROM observations WHERE id=? AND source_id=? AND role='user')
 ON CONFLICT(source_id,operation_id) DO UPDATE SET source_generation=excluded.source_generation,
 completed_ms=excluded.completed_ms,duration_ms=CASE WHEN native_executions.derived=0 AND (excluded.derived=1 OR excluded.duration_ms IS NULL)
 THEN coalesce(native_executions.duration_ms,excluded.duration_ms) ELSE excluded.duration_ms END,
 derived=CASE WHEN native_executions.derived=0 AND native_executions.duration_ms IS NOT NULL THEN 0 ELSE excluded.derived END
 WHERE evidence_id=excluded.evidence_id AND child_session_id=excluded.child_session_id AND usage_id=excluded.usage_id`,
			id, generation, op.Evidence, op.Operation, op.Child, op.Usage, op.CompletedMS, op.DurationMS, op.Derived, op.Evidence, id)
		if e != nil {
			return e
		}
		if n, e := r.RowsAffected(); e != nil || n != 1 {
			return ErrConflict
		}
	}
	return tx.Commit()
}

// An interval belongs to an observation, not a session. Only Codex has
// offset-bounded per-instruction counters. Only a verified single owner may claim a Hermes session counter.
type CodexResponse struct {
	Model                                   string
	ID                                      string
	Input, Cached, Write, Output, Reasoning *int64
}

type InstructionSpan struct {
	Dependencies            []string // indivisible turn, checked against live links on each read
	InitialOrdinal          int64
	Interrupted             bool
	VerifiedAbort           bool
	ResponseOnly            bool // collector guard, never needed by persisted receipt readers
	Proof                   *HermesProof
	Responses               []CodexResponse
	Evidence, Basis         string
	Model                   string
	Start, End, First, Last int64
}

// Existing rows use 1 to withhold timing. Value 2 marks a native abort
// boundary authenticated by the JSONL resource pass.
func codexInterruptProof(span InstructionSpan) int {
	if span.Interrupted && span.VerifiedAbort {
		return 2
	}
	if span.Interrupted {
		return 1
	}
	return 0
}

func (s *Store) SaveInstructionSpans(ctx context.Context, id string, cursor CursorState, spans []InstructionSpan, unallocated ...string) error {
	return s.saveInstructionSpans(ctx, id, cursor, spans, nil, nil, unallocated, nil, nil)
}
func (s *Store) SaveWindowSpans(ctx context.Context, id string, cursor CursorState, spans []InstructionSpan, requests map[string]string, sessions ...HermesSessionProof) error {
	if requests == nil {
		return ErrConflict
	}
	return s.saveInstructionSpans(ctx, id, cursor, spans, requests, sessions, nil, nil, nil)
}

// SaveCodexResources binds the model evidence and resource rows to the same
// authenticated prefix. Model evidence needs no associated resource row.
func (s *Store) SaveCodexResources(ctx context.Context, id string, cursor CursorState, spans []InstructionSpan, unallocated []string, models map[string]string, reasoning []NativeReasoning) error {
	return s.saveInstructionSpans(ctx, id, cursor, spans, nil, nil, unallocated, models, reasoning)
}

func (s *Store) SaveHermesResources(ctx context.Context, id string, cursor CursorState, spans []InstructionSpan, requests, models map[string]string, sessions ...HermesSessionProof) error {
	if requests == nil {
		return ErrConflict
	}
	return s.saveInstructionSpans(ctx, id, cursor, spans, requests, sessions, nil, models, nil)
}

func (s *Store) saveInstructionSpans(ctx context.Context, id string, cursor CursorState, spans []InstructionSpan, requests map[string]string, sessions []HermesSessionProof, unallocated []string, models map[string]string, reasoning []NativeReasoning) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var harness string
	if e = tx.QueryRowContext(ctx, "SELECT harness FROM sources WHERE source_id=? AND status='complete' AND generation=? AND source_size=? AND offset=? AND fingerprint=? AND source_identity=?", id, cursor.Generation, cursor.SourceSize, cursor.Offset, cursor.Fingerprint, cursor.SourceIdentity).Scan(&harness); e != nil {
		return ErrConflict
	}
	if models != nil {
		if (harness != "codex" || cursor.Offset != cursor.SourceSize) && (harness != "hermes" || requests == nil) {
			return ErrConflict
		}
		if _, e = tx.ExecContext(ctx, "DELETE FROM instruction_models WHERE source_id=? AND generation<>?", id, cursor.Generation); e != nil {
			return e
		}
		for evidence, model := range models {
			if !digest(evidence) || !agentrecord.ValidModel(model) {
				continue
			}
			if _, e = tx.ExecContext(ctx, `INSERT INTO instruction_models(evidence_id,source_id,generation,model)
 SELECT id,source_id,?,? FROM observations WHERE id=? AND source_id=? AND role='user'
 ON CONFLICT(evidence_id) DO UPDATE SET model=excluded.model,generation=excluded.generation`,
				cursor.Generation, model, evidence, id); e != nil {
				return e
			}
		}
	}

	// A completed multi-message turn has no per-message duration. Bind
	// only the existing links to the authenticated prefix, without a span.
	for _, ev := range unallocated {
		if harness != "codex" || cursor.Offset != cursor.SourceSize || !digest(ev) {
			return ErrConflict
		}
		if _, e = tx.ExecContext(ctx, `INSERT OR IGNORE INTO codex_append_proofs(decision_id,fingerprint,size)
 SELECT d.id,s.fingerprint,s.offset FROM reconciliation_decisions d
 JOIN sources s ON s.source_id=d.source_id AND s.generation=d.source_generation
 AND s.source_identity=d.source_identity `+exactLinkSource+`
 WHERE d.source_id=? AND d.evidence_id=? AND d.outcome='linked'
 AND EXISTS(SELECT 1 FROM reconciliation_links l WHERE l.decision_id=d.id)`, id, ev); e != nil {
			return e
		}
	}
	// One verified pass covers all current links for this source.
	type hermesSpanKey struct {
		evidence string
		start    int64
		end      int64
	}
	var priorHermesModels map[hermesSpanKey]string
	if requests != nil {
		if harness != "hermes" {
			return ErrConflict
		}
		// Rotated native logs need not remain available after a model has
		// been verified. Keep it only for the same complete, unchanged span.
		priorHermesModels = map[hermesSpanKey]string{}
		rows, err := tx.QueryContext(ctx, `SELECT evidence_id,start_ms,end_ms,model FROM instruction_spans
 WHERE source_id=? AND generation=? AND basis='derived-parent' AND model IS NOT NULL`, id, cursor.Generation)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k hermesSpanKey
			var model string
			if err := rows.Scan(&k.evidence, &k.start, &k.end, &model); err != nil {
				rows.Close()
				return err
			}
			priorHermesModels[k] = model
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for ev := range requests {
			if _, e = tx.ExecContext(ctx, "DELETE FROM instruction_spans WHERE source_id=? AND evidence_id=?", id, ev); e != nil {
				return e
			}
		}
	} else if _, e = tx.ExecContext(ctx, "DELETE FROM instruction_spans WHERE source_id=?", id); e != nil {
		return e
	}
	for _, v := range spans {
		if requests != nil && requests[v.Evidence] == "" || !digest(v.Evidence) || v.Start <= 0 || v.End < v.Start {
			return ErrConflict
		}
		switch harness {
		case "hermes":
			if v.Basis != "derived-parent" && v.Basis != "derived-prefix" || v.First != 0 || v.Last != 0 {
				return ErrConflict
			}
		case "codex":
			if v.Basis != "native-turn" && v.Basis != "event-turn" && v.Basis != "usage-only" ||
				(v.ResponseOnly || v.Basis == "usage-only") && len(v.Responses) == 0 || v.First < 0 || v.Last <= v.First || v.Last >= cursor.Offset {
				return ErrConflict
			}
		default:
			return ErrConflict
		}
		op := s.ScopedID("instruction", id, v.Evidence, strconv.FormatInt(v.Start, 10))
		var usage string
		if v.Proof != nil {
			if harness != "hermes" || v.Basis != "derived-parent" || requests[v.Evidence] == "" {
				return ErrConflict
			}
			usage, e = bindHermesUsage(ctx, tx, id, requests[v.Evidence], v.Proof)
			if e != nil {
				return e
			}
		}
		model := modelName(v.Model)
		if model == "" && v.Basis == "derived-parent" {
			model = priorHermesModels[hermesSpanKey{v.Evidence, v.Start, v.End}]
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO instruction_spans(source_id,generation,evidence_id,operation_id,start_ms,end_ms,basis,first_offset,last_offset,usage_id,model)
 SELECT ?,?,?,?,?,?,?,?,?,?,? WHERE EXISTS(
  SELECT 1 FROM observations WHERE id=? AND source_id=? AND role='user' AND timestamp_ms<=?)`,
			id, cursor.Generation, v.Evidence, op, v.Start, v.End, v.Basis, v.First, v.Last, nullID(usage), nullID(model), v.Evidence, id, v.End)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return ErrConflict
		}
		if harness == "codex" && (len(v.Dependencies) > 0 || v.InitialOrdinal > 0 || v.Interrupted) {
			deps, err := json.Marshal(v.Dependencies)
			if err != nil {
				return err
			}
			var first any
			if v.InitialOrdinal > 0 {
				if v.InitialOrdinal <= v.First || v.InitialOrdinal >= v.Last {
					return ErrConflict
				}
				first = v.InitialOrdinal
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO codex_turn_proofs VALUES(?,?,?,?,?)", id, op, string(deps), first, codexInterruptProof(v)); err != nil {
				return err
			}
		}
		for _, u := range v.Responses {
			if harness != "codex" || !digest(u.ID) {
				return ErrConflict
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO codex_responses VALUES(?,?,?,?,?,?,?,?,?)`, id, op, u.ID, u.Input, u.Cached, u.Write, u.Output, u.Reasoning, modelName(u.Model)); err != nil {
				return err
			}
		}
	}
	if requests != nil {
		if e = saveHermesSessions(ctx, tx, id, cursor.Generation, requests, sessions); e != nil {
			return e
		}
	}
	if reasoning != nil {
		if e = writeNativeReasoning(ctx, tx, id, cursor, reasoning); e != nil {
			return e
		}
	}

	return tx.Commit()
}

// Model totals live only in the local work report. Per-response tokens
// stay split even when an operation has no single model time owner.
type ModelWork struct {
	Duration *int64 `json:"execution_ms"`
	tokenCounters
}
type tokenCounters struct {
	Tokens      *int64 `json:"total_tokens"`
	TokenTotals int    `json:"totalled_events"`
	TokenEvents int    `json:"usage_events"`
	Input       *int64 `json:"input_tokens"`
	Cached      *int64 `json:"cached_tokens"`
	CacheWrite  *int64 `json:"cache_write_tokens"`
	Output      *int64 `json:"output_tokens"`
	Reasoning   *int64 `json:"reasoning_tokens"`
}

func (c *tokenCounters) addTokens(total, in, cached, write, output, reason sql.NullInt64) error {
	c.TokenEvents++
	if total.Valid {
		c.TokenTotals++
	}
	for _, item := range []struct {
		dest  **int64
		value sql.NullInt64
	}{{&c.Tokens, total}, {&c.Input, in}, {&c.Cached, cached}, {&c.CacheWrite, write}, {&c.Output, output}, {&c.Reasoning, reason}} {
		if err := addMeasured(item.dest, item.value); err != nil {
			return err
		}
	}
	return nil
}
func (m *NativeWork) model(name string) *ModelWork {
	if m.Models == nil {
		m.Models = make(map[string]*ModelWork)
	}
	if m.Models[name] == nil {
		m.Models[name] = &ModelWork{}
	}
	return m.Models[name]
}

type NativeWork struct {
	SessionUsage       int                   `json:"hermes_session_usage_events,omitempty"`
	UnknownSessions    int                   `json:"hermes_sessions_without_usage,omitempty"`
	Models             map[string]*ModelWork `json:"by_model,omitempty"`
	SharedUsage        int                   `json:"shared_usage_events,omitempty"`
	UnallocatedParents int                   `json:"hermes_requests_without_parent_usage,omitempty"`
	tokenCounters
	HumanSource string `json:"human_source,omitempty"`
	Derived     int    `json:"derived_intervals,omitempty"`
	Human       *int64 `json:"human_ms,omitempty"`
	Elapsed     *int64 `json:"elapsed_ms"`
	Unknown     int    `json:"requests_without_time"`
	Shared      int    `json:"shared_operations"`
	Requests    int    `json:"matched_requests"`
	Operations  int    `json:"completed_operations"`
	Timed       int    `json:"timed_operations"`
	Duration    *int64 `json:"execution_ms"`
}
type TaskWorkReport struct {
	Samples      []*WorkSample          `json:"-"`
	Agents       map[string]*NativeWork `json:"by_agent"`
	Total        NativeWork             `json:"unique"`
	Tasks        map[string]*NativeWork `json:"by_task"`
	MeasuredOnly bool                   `json:"measured_only"`
}

type workAccumulator struct {
	metrics                     *NativeWork
	intervals                   [][2]int64
	timed                       map[string]bool
	requests, operations, usage map[string]bool
}

func accumulator(n *NativeWork) *workAccumulator {
	return &workAccumulator{metrics: n, requests: map[string]bool{}, operations: map[string]bool{}, usage: map[string]bool{}, timed: map[string]bool{}}
}
func addMeasured(dest **int64, n sql.NullInt64) error {
	if !n.Valid {
		return nil
	}
	if *dest == nil {
		*dest = new(int64)
	}
	if n.Int64 < 0 || **dest > math.MaxInt64-n.Int64 {
		return errors.New("invalid native counter")
	}
	**dest += n.Int64
	return nil
}

// Account whole completed operations in the UTC window of their native
// completion. Parent intervals exclude the union of verified children. Delta
// events and single-child cumulative counters are intentionally disjoint.
const taskWorkQuery = `WITH RECURSIVE linked AS (` + currentWorkLinks + ` AND (?3='' OR d.scope_id=?3)),
 -- A relocated transcript can leave an inactive file with identical
 -- observations. Never treat its shadow as a second instruction. Two
 -- live sources still conflict, as do divergent response counters.
 boundaries AS NOT MATERIALIZED (
 SELECT o.* FROM observations o JOIN sources s ON s.source_id=o.source_id
 WHERE o.role='user' AND (s.harness<>'claude' OR s.status<>'missing')),
 -- Walk Claude assistant/tool UUID edges within one file, never through a
 -- new human message. OpenCode references the original user on every reply.
 roots AS (
 SELECT DISTINCT a.evidence_id,a.session_id,a.turn_id,a.timestamp_ms,a.harness,a.source_id,s.type
 FROM linked a JOIN sources s ON s.source_id=a.source_id
 WHERE a.harness IN ('claude','opencode') AND a.turn_id IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM boundaries o WHERE o.turn_id=a.turn_id AND o.role='user' AND o.id<>a.evidence_id)),
 edges(ev,sid,src,node,at_ms) AS (
 SELECT evidence_id,session_id,source_id,turn_id,timestamp_ms FROM roots
 UNION
 -- Structural nodes carry no time. Their recorded timestamp may
 -- precede the parent by a millisecond. The next real observation
 -- must still be monotone relative to the last real observation.
 SELECT e.ev,e.sid,e.src,o.node_id,CASE WHEN o.kind='lineage' THEN e.at_ms ELSE o.timestamp_ms END FROM edges e
 JOIN roots a ON e.ev=a.evidence_id AND a.harness='claude'
 JOIN observations o ON o.source_id=e.src AND o.session_id=e.sid AND o.turn_id=e.node
 WHERE ((o.role IN ('assistant','tool') AND o.timestamp_ms>=e.at_ms) OR (o.kind='lineage' AND o.role='' AND o.completed_ms IS NULL)) AND o.node_id IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM boundaries u WHERE u.session_id=e.sid AND u.role='user'
 AND u.id<>e.ev AND (u.turn_id=o.node_id OR u.timestamp_ms BETWEEN a.timestamp_ms AND o.timestamp_ms))
 AND NOT EXISTS(SELECT 1 FROM observations dup WHERE dup.source_id=e.src AND dup.node_id=o.node_id AND dup.id<>o.id)),
 owners AS (
 SELECT e.* FROM edges e
 UNION ALL
 SELECT a.evidence_id,a.session_id,ss.source_id,a.turn_id,a.timestamp_ms FROM roots a
 JOIN source_sessions ss ON ss.session_id=a.session_id JOIN sources s ON s.source_id=ss.source_id
 WHERE a.harness='opencode' AND a.type='json' AND s.harness='opencode' AND s.type='json'
 AND ss.source_id<>a.source_id AND s.status='complete'),
 terminal AS (
 SELECT e.ev,max(o.completed_ms) AS finish FROM owners e
 JOIN observations o ON o.source_id=e.src AND o.session_id=e.sid AND o.turn_id=e.node
 WHERE o.role IN ('assistant','tool') AND o.timestamp_ms>=e.at_ms
 GROUP BY e.ev HAVING count(o.completed_ms)=1 AND max(o.completed_ms)>=max(o.timestamp_ms)),
 work AS (
 SELECT a.*,x.operation_id,x.duration_ms,x.usage_id,x.child_session_id,x.completed_ms AS finished, CASE WHEN x.derived=1 THEN 'derived-worker' ELSE '' END AS basis,0 AS first_offset,0 AS last_offset,'' AS execution_model
 FROM linked a JOIN native_executions x ON x.evidence_id=a.evidence_id AND x.source_id=a.source_id AND x.source_generation=a.source_generation
 WHERE a.harness='hermes' AND NOT EXISTS (SELECT 1 FROM native_executions z WHERE z.source_id=x.source_id AND z.source_generation=x.source_generation AND z.child_session_id=x.child_session_id AND z.operation_id<>x.operation_id)
 AND x.completed_ms>=?1 AND x.completed_ms<?2
 UNION ALL
 SELECT a.*,i.operation_id,CASE WHEN proof.interrupted=1 OR i.basis='usage-only' THEN NULL ELSE i.end_ms-i.start_ms END,i.usage_id,a.session_id,i.end_ms,
 CASE WHEN json_array_length(proof.dependencies)>1 THEN CASE WHEN i.basis='usage-only' THEN 'shared-usage' ELSE 'shared-turn' END ELSE i.basis END,i.first_offset,i.last_offset,coalesce(i.model,'')
 FROM linked a JOIN instruction_spans i ON i.evidence_id=a.evidence_id AND i.source_id=a.source_id AND i.generation=a.source_generation
 LEFT JOIN codex_turn_proofs proof ON proof.operation_id=i.operation_id AND proof.source_id=i.source_id
 WHERE i.basis<>'background-tool' AND i.end_ms>=?1 AND i.end_ms<?2
 UNION ALL
 SELECT a.*,t.id,t.ended_ms-t.started_ms,NULL,t.session_id,t.ended_ms,'event-turn',0,0,'' FROM linked a JOIN turns t ON t.id=a.turn_id AND t.session_id=a.session_id
 WHERE a.harness IN ('codex','kimi')
 AND (a.harness<>'codex' OR (NOT EXISTS(SELECT 1 FROM instruction_spans x WHERE x.source_id=a.source_id AND x.generation=a.source_generation)
 AND NOT EXISTS(SELECT 1 FROM observations o WHERE o.turn_id=t.id AND (o.role='assistant' OR o.kind='usage') AND o.timestamp_ms<a.timestamp_ms)))
 AND NOT EXISTS(SELECT 1 FROM instruction_spans i WHERE i.evidence_id=a.evidence_id AND i.source_id=a.source_id AND i.generation=a.source_generation) AND t.status='completed' AND t.started_ms>0 AND t.ended_ms>=t.started_ms AND t.ended_ms>=?1 AND t.ended_ms<?2
 AND NOT EXISTS (SELECT 1 FROM observations o WHERE o.turn_id=t.id AND o.role='user' AND o.id<>a.evidence_id)
 UNION ALL
 SELECT a.*,a.turn_id,t.finish-a.timestamp_ms,NULL,a.session_id,t.finish,'event-turn',0,0,''
 FROM linked a JOIN terminal t ON t.ev=a.evidence_id
 WHERE t.finish>=?1 AND t.finish<?2 AND t.finish>a.timestamp_ms
 AND NOT EXISTS(SELECT 1 FROM boundaries z WHERE z.session_id=a.session_id AND z.role='user' AND z.id<>a.evidence_id AND z.timestamp_ms BETWEEN a.timestamp_ms AND t.finish)
 UNION ALL SELECT a.*,NULL,NULL,NULL,a.session_id,a.timestamp_ms,'',0,0,'' FROM linked a WHERE a.timestamp_ms>=?1 AND a.timestamp_ms<?2)
 SELECT w.harness,w.finished,w.timestamp_ms,w.scope_id,w.evidence_id,w.task_id,w.operation_id,w.duration_ms,w.basis,
 coalesce(r.response_id,u.id),u.semantics,coalesce(r.input_tokens,u.input_tokens),coalesce(r.cached_tokens,u.cached_tokens),
 coalesce(r.cache_write_tokens,u.cache_write_tokens),coalesce(r.output_tokens,u.output_tokens),coalesce(r.reasoning_tokens,u.reasoning_tokens),coalesce(r.model,u.model,''),u.native_total,coalesce(w.session_id,''),r.response_id IS NOT NULL,w.execution_model
 FROM work w LEFT JOIN codex_responses r ON w.harness='codex' AND r.source_id=w.source_id AND r.operation_id=w.operation_id
 -- When a native response exists, probe a NULL usage key so SQLite
 -- cannot scan every counter in the same long session for each response.
 LEFT JOIN usage_events u ON u.session_id=CASE
     WHEN r.response_id IS NOT NULL OR (w.harness='codex' AND w.operation_id IS NULL) THEN NULL
     ELSE w.child_session_id END
 AND (u.source_id=w.source_id OR w.harness='opencode')
 AND ((w.harness='kimi' AND u.turn_id=w.operation_id AND u.scope_kind='message'
      AND u.semantics='delta' AND u.timestamp_ms BETWEEN w.finished-w.duration_ms AND w.finished)
 OR (w.harness='kilocode' AND u.scope_id=w.evidence_id AND u.scope_kind='message'
     AND u.semantics='delta' AND u.timestamp_ms>=w.timestamp_ms AND u.timestamp_ms<?2)
 OR (w.harness='hermes' AND u.id=w.usage_id AND u.scope_kind='session' AND u.semantics='cumulative')
 OR (w.harness='codex' AND ((w.last_offset>0 AND u.ordinal>w.first_offset AND u.ordinal<w.last_offset)
 OR (w.last_offset=0 AND u.turn_id=w.operation_id AND u.timestamp_ms BETWEEN w.finished-w.duration_ms AND w.finished))
     AND (u.semantics='delta' OR (u.semantics='cumulative' AND u.scope_kind='owner')))
 OR (w.harness IN ('claude','opencode') AND u.scope_kind='message'
     AND u.semantics=CASE w.harness WHEN 'claude' THEN 'cumulative' ELSE 'delta' END
     AND u.timestamp_ms>=w.timestamp_ms AND u.timestamp_ms<?2
     AND ((w.operation_id IS NOT NULL AND u.timestamp_ms<=w.finished) OR
          (w.operation_id IS NULL AND NOT EXISTS (SELECT 1 FROM terminal t WHERE t.ev=w.evidence_id)))
     AND EXISTS(SELECT 1 FROM owners p WHERE p.ev=w.evidence_id AND p.src=u.source_id AND p.node=u.turn_id AND p.at_ms<=u.timestamp_ms)
     AND NOT EXISTS(SELECT 1 FROM boundaries next WHERE next.session_id=w.session_id AND next.role='user' AND next.id<>w.evidence_id AND next.timestamp_ms BETWEEN w.timestamp_ms AND u.timestamp_ms)
     AND NOT EXISTS (SELECT 1 FROM usage_events other WHERE other.scope_kind='message' AND other.scope_id=u.scope_id AND other.id<>u.id
       AND NOT(w.harness='claude' AND other.session_id=u.session_id AND other.turn_id IS u.turn_id
       AND other.ordinal=u.ordinal AND other.timestamp_ms=u.timestamp_ms AND other.model IS u.model
       AND other.input_tokens IS u.input_tokens AND other.output_tokens IS u.output_tokens
       AND other.cached_tokens IS u.cached_tokens AND other.cache_write_tokens IS u.cache_write_tokens
       AND other.semantics=u.semantics AND (other.reasoning_tokens IS NULL OR other.reasoning_tokens IS u.reasoning_tokens)
       AND EXISTS(SELECT 1 FROM sources gone WHERE gone.source_id=other.source_id AND gone.harness='claude' AND gone.status='missing')))))
 ORDER BY w.timestamp_ms,w.evidence_id,w.finished,w.operation_id,w.task_id,u.id`

func (s *Store) taskWork(ctx context.Context, tx *sql.Tx, lo, hi int64, scope string, publication ...*PublicationWork) (*TaskWorkReport, error) {
	rows, e := tx.QueryContext(ctx, taskWorkQuery, lo, hi, scope)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := &TaskWorkReport{Tasks: map[string]*NativeWork{}, MeasuredOnly: true, Agents: map[string]*NativeWork{}}
	total := accumulator(&out.Total)
	byTask := map[string]*workAccumulator{}
	byAgent := map[string]*workAccumulator{}
	samples := map[string]*WorkSample{}
	owners := map[string]*workAccumulator{}
	requests := map[string]int{}
	overrides := map[[3]string]bool{}
	sharedEvidence := map[[3]string][]string{}
	modelOf := map[*WorkSample]string{}
	parentUsage := map[int]bool{}
	softFailures := map[string]bool{}
	deferNative := func(agent, evidence, id, reason string) {
		if !softFailures[id] {
			softFailures[id] = true
			if len(softFailures) <= 5 {
				slog.Warn("native resource deferred", "stage", "resource_reconciliation", "harness", agent, "observation", evidence[:min(12, len(evidence))], "reason", reason)
			}
		}
	}
	for rows.Next() {
		var scope, ev, task, agent, basis, model, session, executionModel string
		var responseUsage bool
		var native sql.NullInt64
		var finished, at int64
		var op, usage, semantics sql.NullString
		var dur, in, cached, write, output, reason sql.NullInt64
		if e = rows.Scan(&agent, &finished, &at, &scope, &ev, &task, &op, &dur, &basis, &usage, &semantics, &in, &cached, &write, &output, &reason, &model, &native, &session, &responseUsage, &executionModel); e != nil {
			return nil, e
		}
		if agent == "codex" && semantics.String == "cumulative" {
			ok, err := s.codexIncrement(ctx, tx, usage.String, &in, &cached, &write, &output, &reason)
			if err != nil {
				return nil, err
			}
			if !ok {
				usage.Valid = false
			}
		}
		// Placeholder rows have no operation. Their override result must
		// never substitute for checking the dependencies of a shared turn.
		lookup := [3]string{scope, ev, task}
		shared := basis == "shared-turn" || basis == "shared-usage"
		if shared {
			lookup[1] = op.String
		}
		blocked, checked := overrides[lookup]
		if !checked {
			blocked, e = s.workBlocked(ctx, tx, scope, ev, task)
			if e != nil {
				return nil, e
			}
			overrides[lookup] = blocked
		}
		if shared && !blocked && !checked {
			dependencies, err := s.sharedTurn(ctx, tx, op.String, scope, task)
			if err != nil {
				return nil, err
			}
			blocked = len(dependencies) < 2
			sharedEvidence[lookup] = dependencies
			overrides[lookup] = blocked
		}
		if blocked {
			continue
		}
		if dur.Valid && (dur.Int64 < 0 || dur.Int64 > finished) {
			deferNative(agent, ev, op.String, "invalid_native_interval")
			dur = sql.NullInt64{}
		}
		var tokens sql.NullInt64
		if usage.Valid {
			tokens, e = tokenTotal(agent, in, cached, write, &output, reason, native)
			if e != nil {
				deferNative(agent, ev, usage.String, "invalid_native_usage")
				usage = sql.NullString{}
			} else if model = modelName(model); model == "" {
				model = "unknown"
			}
		}

		// A token-only envelope retains its physical key for ownership and
		// deduplication, without inventing an operation measurement.
		measuredOperation := op.Valid && basis != "usage-only" && basis != "shared-usage"
		if len(publication) != 0 {
			p := publication[0]
			p.recordRequest(ev, agent, task, at)
			p.Sessions[ev] = session
			dependencies := sharedEvidence[lookup]
			if len(dependencies) == 0 {
				dependencies = []string{ev}
			}
			publishedBasis := basis
			if agent == "hermes" && measuredOperation && basis == "" {
				// Only the verified delegated-child path produces an unlabelled
				// Hermes operation. Its ownership is derived even with native time.
				publishedBasis = "derived-worker"
			}
			if measuredOperation {
				for _, request := range dependencies {
					p.recordMeasurement("operation", op.String, publishedBasis, request, task, executionModel, finished, dur, [6]sql.NullInt64{})
				}
			}
			if usage.Valid {
				usageBasis := publishedBasis
				if agent == "codex" {
					usageBasis = "native-counter"
					if responseUsage {
						usageBasis = "native-response"
					}
				}
				for _, request := range dependencies {
					p.recordMeasurement("usage", usage.String, usageBasis, request, task, model, finished, sql.NullInt64{},
						[6]sql.NullInt64{in, cached, write, output, reason, tokens})
				}
			}
		}
		if byTask[task] == nil {
			out.Tasks[task] = &NativeWork{}
			byTask[task] = accumulator(out.Tasks[task])
		}
		if byAgent[agent] == nil {
			out.Agents[agent] = &NativeWork{}
			byAgent[agent] = accumulator(out.Agents[agent])
		}
		if requests[ev] == 0 {
			requests[ev] = len(requests) + 1
		}
		// Keep a request with no operation as an explicit unknown. Every operation
		// has one local identity, even if the user requested several tasks.
		key := op.String
		if !op.Valid {
			key = "request:" + ev
		}
		sample := samples[key]
		if sample == nil {
			sample = &WorkSample{Basis: basis, Request: requests[ev], Agent: agent, At: at, End: finished, Scope: scope, Operation: measuredOperation}
			samples[key] = sample
			owners[key] = accumulator(&sample.NativeWork)
			out.Samples = append(out.Samples, sample)
			modelOf[sample] = executionModel
		}
		if usage.Valid {
			if agent == "hermes" && basis == "derived-parent" {
				parentUsage[sample.Request] = true
			}
			if prev := modelOf[sample]; prev != "" && prev != model {
				modelOf[sample] = "mixed"
			} else {
				modelOf[sample] = model
			}
		}
		if !slices.Contains(sample.Tasks, task) {
			sample.Tasks = append(sample.Tasks, task)
		}
		for _, a := range []*workAccumulator{total, byTask[task], byAgent[agent], owners[key]} {
			m := a.metrics
			if !a.requests[ev] {
				a.requests[ev] = true
				m.Requests++
			}
			if measuredOperation && !a.operations[op.String] {
				a.operations[op.String] = true
				m.Operations++
				if dur.Valid {
					m.Timed++
					if basis != "" && basis != "native-turn" {
						m.Derived++
						out.MeasuredOnly = false
					}
					a.timed[ev] = true
					a.intervals = append(a.intervals, [2]int64{finished - dur.Int64, finished})
					if e = addMeasured(&m.Duration, dur); e != nil {
						return nil, e
					}
				}
			}
			if usage.Valid && !a.usage[usage.String] {
				a.usage[usage.String] = true
				if err := m.addTokens(tokens, in, cached, write, output, reason); err != nil {
					return nil, err
				}
				if a != owners[key] {
					if err := m.model(model).addTokens(tokens, in, cached, write, output, reason); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	if len(softFailures) > 0 {
		slog.Warn("native resource pass continued", "stage", "resource_reconciliation", "deferred_measurements", len(softFailures))
		if len(publication) != 0 {
			publication[0].DeferredResources = len(softFailures)
		}
	}

	if e = rows.Err(); e != nil {
		return nil, e
	}
	if len(publication) != 0 {
		for id, sample := range samples {
			m := publication[0].Measurements[[2]string{"operation", id}]
			if model := modelOf[sample]; m != nil && m.Model == "" && model != "unknown" {
				m.Model = model
			}
		}
	}
	if e = s.addHermesSessions(ctx, tx, lo, hi, scope, out, total, byAgent, byTask, publication...); e != nil {
		return nil, e
	}
	if len(out.Tasks) == 0 {
		return nil, nil
	}
	total.finish()
	for _, a := range byAgent {
		a.finish()
	}
	for id, a := range byTask {
		a.finish()
		var sum int64
		if e = tx.QueryRowContext(ctx, `SELECT coalesce(sum(min(end_ms,?2)-max(start_ms,?1)),0) FROM time_entries WHERE task_id=?3 AND start_ms<?2 AND end_ms>?1`, lo, hi, id).Scan(&sum); e != nil {
			return nil, e
		}
		a.metrics.Human = &sum
	}
	for _, s := range out.Samples {
		targets := []*NativeWork{&out.Total, out.Agents[s.Agent]}
		for _, task := range s.Tasks {
			targets = append(targets, out.Tasks[task])
		}
		for _, m := range targets {
			if !s.Operation && s.Request > 0 && s.Agent == "hermes" && !parentUsage[s.Request] {
				m.UnallocatedParents++
			}
			if len(s.Tasks) > 1 {
				if s.Operation {
					m.Shared++
				}
				m.SharedUsage += s.TokenEvents
			}
			if s.Duration != nil {
				name := modelOf[s]
				if name == "" {
					name = "unknown"
				}
				if e = addMeasured(&m.model(name).Duration, sql.NullInt64{Valid: true, Int64: *s.Duration}); e != nil {
					return nil, e
				}
			}
		}
	}
	return out, nil
}

// Codex input has already had cached reads removed in localCodexUsage.
// Claude input includes cache creation. Hermes records reads and writes
// separately. Reasoning is contained in output. Never add it a second time.
func tokenTotal(agent string, in, cached, write sql.NullInt64, output *sql.NullInt64, reason, native sql.NullInt64) (sql.NullInt64, error) {
	var empty sql.NullInt64
	if agent == "kilocode" {
		// Both cache categories are subsets of the UI's total input.
		if !in.Valid || !output.Valid || !native.Valid || native.Int64 < in.Int64 || native.Int64-in.Int64 != output.Int64 {
			return empty, nil
		}
		return native, nil
	}
	if agent != "kimi" && agent != "hermes" && agent != "codex" && agent != "claude" && agent != "opencode" {
		return empty, nil
	}
	fields := []sql.NullInt64{in, cached, *output}
	if agent == "kimi" || agent == "hermes" || agent == "opencode" {
		fields = append(fields, write)
	}
	var total *int64
	for _, n := range fields {
		if !n.Valid {
			return empty, nil
		}
		if err := addMeasured(&total, n); err != nil {
			return empty, err
		}
	}
	// OpenCode providers disagree on whether reasoning is included.
	// Only normalize to inclusive output if the native total proves the
	// exclusive form. Don't infer totals from overlapping categories.
	if agent == "opencode" {
		if !native.Valid && reason.Valid && reason.Int64 == 0 && cached.Int64 == 0 && write.Int64 == 0 {
			return sql.NullInt64{Valid: true, Int64: *total}, nil
		}
		if !reason.Valid || !native.Valid {
			return empty, nil
		}
		switch {
		case native.Int64 == *total && reason.Int64 <= output.Int64:
		case native.Int64 > *total && native.Int64-*total == reason.Int64:
			output.Int64 += reason.Int64
			*total = native.Int64
		default:
			return empty, nil
		}
	}
	return sql.NullInt64{Valid: true, Int64: *total}, nil
}

func (a *workAccumulator) finish() {
	a.metrics.Unknown = len(a.requests) - len(a.timed)
	spans := a.intervals
	if len(spans) == 0 {
		return
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	var end, elapsed int64
	for _, s := range spans {
		elapsed += max(int64(0), s[1]-max(end, s[0]))
		end = max(end, s[1])
	}
	a.metrics.Elapsed = &elapsed
}

// Internal projection only. No persistent evidence, session or worker IDs
// cross the extension boundary.
type WorkSample struct {
	NativeWork
	Scope, Agent, Basis string
	Request             int
	Tasks               []string
	At, End             int64
	Operation           bool
}

func (s *Store) WorkSamples(ctx context.Context, scope string, lo, hi int64) ([]*WorkSample, error) {
	tx, e := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	if !digest(scope) || !validTimeWindow(lo, hi) {
		return nil, ErrConflict
	}
	report, e := s.taskWork(ctx, tx, lo, hi, scope)
	if e != nil || report == nil {
		return nil, e
	}
	return report.Samples, nil
}

// Never charge an owner's lifetime total to its first observed turn. A
// missing baseline, owner shared with a fork, mixed counter sequence or
// reset leaves this measurement unknown.
func (s *Store) codexIncrement(ctx context.Context, tx *sql.Tx, id string, in, cached, write, output, reason *sql.NullInt64) (bool, error) {
	var prev [5]sql.NullInt64
	rows, err := tx.QueryContext(ctx, `SELECT u.source_id,u.ordinal,p.id,p.ordinal,p.input_tokens,p.cached_tokens,p.cache_write_tokens,p.output_tokens,p.reasoning_tokens
 FROM usage_events u JOIN usage_events p ON p.scope_kind='owner' AND p.scope_id=u.scope_id
 AND p.source_id=u.source_id AND p.session_id=u.session_id AND p.ordinal<u.ordinal AND p.timestamp_ms<=u.timestamp_ms
 WHERE u.id=? AND NOT EXISTS(SELECT 1 FROM usage_events f WHERE f.scope_kind='owner' AND f.scope_id=u.scope_id
 AND (f.source_id<>u.source_id OR f.session_id<>u.session_id OR f.semantics<>'cumulative'
 OR (f.ordinal<u.ordinal AND f.timestamp_ms>u.timestamp_ms)))
 ORDER BY p.ordinal DESC`, id)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	// A desktop compaction record projects a transient context snapshot.
	// It is neither a billable increment nor a baseline for the next one.
	// Use the collector's immutable record identity, never a size heuristic.
	found := false
	for rows.Next() {
		var source, previous string
		var currentN, previousN int64
		if err := rows.Scan(&source, &currentN, &previous, &previousN, &prev[0], &prev[1], &prev[2], &prev[3], &prev[4]); err != nil {
			return false, err
		}
		compacted := func(offset int64) string {
			return s.ScopedID("usage", source, strconv.FormatInt(offset, 10), "compacted", "")
		}
		if id == compacted(currentN) {
			return false, nil
		}
		if previous != compacted(previousN) {
			found = true
			break
		}
	}
	if !found {
		if err := rows.Err(); err != nil {
			return false, err
		}
		// Missing baseline is usable only if the native first cumulative
		// snapshot equals its own last-response record and has no other owner.
		var ok bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM usage_events u JOIN codex_turn_proofs p ON p.source_id=u.source_id AND p.initial_ordinal=u.ordinal WHERE u.id=? AND NOT EXISTS(SELECT 1 FROM usage_events z WHERE z.scope_id=u.scope_id AND z.scope_kind='owner' AND (z.source_id<>u.source_id OR z.session_id<>u.session_id OR z.ordinal<u.ordinal OR z.semantics<>'cumulative')))`, id).Scan(&ok)
		return ok, err
	}
	for i, v := range []*sql.NullInt64{in, cached, write, output, reason} {
		if !v.Valid || !prev[i].Valid {
			v.Valid = false
			continue
		}
		if v.Int64 < prev[i].Int64 {
			return false, nil
		}
		v.Int64 -= prev[i].Int64
	}
	return in.Valid && output.Valid && (!reason.Valid || reason.Int64 <= output.Int64), nil
}

func (s *Store) WorkerIntervals(ctx context.Context, source string, generation int64) (map[string][][2]int64, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT evidence_id,completed_ms-duration_ms,completed_ms FROM native_executions WHERE source_id=? AND source_generation=? AND duration_ms IS NOT NULL ORDER BY completed_ms-duration_ms", source, generation)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := map[string][][2]int64{}
	for rows.Next() {
		var id string
		var interval [2]int64
		if e = rows.Scan(&id, &interval[0], &interval[1]); e != nil {
			return nil, e
		}
		out[id] = append(out[id], interval)
	}
	return out, rows.Err()
}

// VerifiedPredecessor is a retrieval hint only. Check the active publication,
// its originating invocation and overrides even for an authenticated cache hit.
// A completed JSONL turn may precede newly appended bytes. Its caller must
// authenticate the original file prefix before allowing that exception.
func (s *Store) VerifiedPredecessor(ctx context.Context, scope, source, identity, ev, task, call string, revision int64, prefix bool) bool {
	sourceCheck := exactLinkSource
	if prefix {
		sourceCheck = ` AND s.harness='codex' AND s.source_size>=d.source_size`
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT count(distinct l.task_id)=1 AND coalesce(max(l.task_id=?1 AND d.invocation_id=?2 AND l.task_revision=?3 AND s.source_identity=?4),0)`+linkOwnership+sourceCheck+linkCatalog+`
 AND d.scope_id=?5 AND d.source_id=?6 AND d.evidence_id=?7
 AND NOT EXISTS(SELECT 1 FROM attribution_overrides WHERE context_id=?8)
 AND EXISTS(SELECT 1 FROM attribution_usage u WHERE u.id=d.invocation_id AND u.model_id=d.model_id AND u.prompt_version=d.prompt_version)`, task, call, revision, identity, scope, source, ev, s.ScopedID("port-override-v4", scope, ev)).Scan(&ok)
	return err == nil && ok
}

func (r *TimeReport) ApplyHumanSnapshot(totals map[string]int64) {
	if r.AIWork == nil {
		return
	}
	matched := false
	for id, t := range r.AIWork.Tasks {
		if n, ok := totals[id]; ok {
			t.Human = &n
			t.HumanSource = "local_bridge"
			matched = true
		}
	}
	// Legacy MVP scopes have their own aggregate. In a semantic-only
	// installation avoid displaying the empty legacy projection as zero
	// human work. Bind the bridge to an actual scoped task first.
	if matched && r.ScopeCount == 0 {
		var total int64
		for _, ms := range totals {
			if ms < 0 || ms > math.MaxInt64-total {
				return
			}
			total += ms
		}
		r.HumanTimeMS = total
		r.HumanSource = "local_bridge"
	}
}

func (s *Store) workBlocked(ctx context.Context, tx *sql.Tx, scope, ev, task string) (bool, error) {
	var choice string
	err := tx.QueryRowContext(ctx, "SELECT choice_id FROM attribution_overrides WHERE context_id=? AND candidate_id=?", s.ScopedID("port-override-v4", scope, ev), s.ScopedID("port-candidate-v4", ev, task)).Scan(&choice)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return err == nil && choice != task, nil
}

// A physical turn is counted once, only while every constituent input
// still has the same single authorized owner, including overrides.
func (s *Store) sharedTurn(ctx context.Context, tx *sql.Tx, op, scope, task string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `WITH linked AS (`+currentWorkLinks+` AND d.scope_id=?1)
 SELECT j.value,coalesce(min(l.task_id),''),count(distinct l.task_id)
 FROM codex_turn_proofs p,json_each(p.dependencies) j LEFT JOIN linked l
 ON l.evidence_id=j.value AND l.source_id=p.source_id
 WHERE p.operation_id=?2 GROUP BY j.value`, scope, op)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dependencies []string
	for rows.Next() {
		var ev, t string
		var count int
		if err = rows.Scan(&ev, &t, &count); err != nil {
			return nil, err
		}
		if count != 1 || t != task {
			return nil, nil
		}
		blocked, err := s.workBlocked(ctx, tx, scope, ev, task)
		if err != nil || blocked {
			return nil, err
		}
		dependencies = append(dependencies, ev)
	}
	return dependencies, rows.Err()
}
