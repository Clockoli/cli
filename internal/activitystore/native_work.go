//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"math"
)

// A link must still belong to the active publication, source revision and
// catalog. A timer's interval is never a gate on legitimate agent work.
const currentWorkLinks = `
 SELECT DISTINCT d.scope_id,d.source_id,d.source_generation,d.evidence_id,l.task_id,o.session_id,o.turn_id,o.timestamp_ms,s.harness
 FROM reconciliation_links l JOIN reconciliation_decisions d ON d.id=l.decision_id
 JOIN reconciliation_publications p ON p.scope_id=d.scope_id AND p.source_id=d.source_id AND p.evidence_id=d.evidence_id
 AND p.algorithm_version=d.algorithm_version AND p.model_id=d.model_id AND p.prompt_version=d.prompt_version
 AND p.context_id=d.context_id AND p.candidate_set_id=d.candidate_set_id AND p.retired=0
 JOIN sources s ON s.source_id=d.source_id AND s.status='complete' AND s.generation=d.source_generation
 AND s.fingerprint=d.source_fingerprint AND s.source_identity=d.source_identity AND s.offset=d.source_offset AND s.source_size=d.source_size
 JOIN observations o ON o.id=d.evidence_id AND o.source_id=s.source_id
 JOIN attribution_tasks t ON t.id=l.task_id AND t.revision=l.task_revision
 JOIN attribution_tasks original ON original.id=d.task_id AND original.revision=d.task_revision
 JOIN time_scopes sc ON sc.id=d.scope_id AND sc.revision=d.scope_revision AND sc.last_completeness='complete'
 WHERE d.outcome='linked' AND o.role='user'
 AND EXISTS(SELECT 1 FROM time_entries te WHERE te.scope_id=d.scope_id AND te.task_id=l.task_id)
 AND NOT EXISTS(SELECT 1 FROM manual_decisions m WHERE m.obs_id=o.id AND
 ((m.action='reject' AND m.task_id=l.task_id) OR (m.action='confirm' AND m.task_id<>l.task_id)))`

type NativeExecution struct {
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
		r, e := tx.ExecContext(ctx, `INSERT INTO native_executions(source_id,source_generation,evidence_id,operation_id,child_session_id,usage_id,completed_ms,duration_ms)
 SELECT ?,?,?,?,?,?,?,? WHERE EXISTS(SELECT 1 FROM observations WHERE id=? AND source_id=? AND role='user')
 ON CONFLICT(source_id,operation_id) DO UPDATE SET source_generation=excluded.source_generation,
 completed_ms=excluded.completed_ms,duration_ms=coalesce(excluded.duration_ms,native_executions.duration_ms)
 WHERE evidence_id=excluded.evidence_id AND child_session_id=excluded.child_session_id AND usage_id=excluded.usage_id`,
			id, generation, op.Evidence, op.Operation, op.Child, op.Usage, op.CompletedMS, op.DurationMS, op.Evidence, id)
		if e != nil {
			return e
		}
		if n, e := r.RowsAffected(); e != nil || n != 1 {
			return ErrConflict
		}
	}
	return tx.Commit()
}

type NativeWork struct {
	Requests    int    `json:"matched_requests"`
	Operations  int    `json:"completed_operations"`
	Timed       int    `json:"timed_operations"`
	Duration    *int64 `json:"execution_ms"`
	TokenEvents int    `json:"usage_events"`
	Input       *int64 `json:"input_tokens"`
	Cached      *int64 `json:"cached_tokens"`
	CacheWrite  *int64 `json:"cache_write_tokens"`
	Output      *int64 `json:"output_tokens"`
	Reasoning   *int64 `json:"reasoning_tokens"`
}
type TaskWorkReport struct {
	Total        NativeWork             `json:"unique"`
	Tasks        map[string]*NativeWork `json:"by_task"`
	MeasuredOnly bool                   `json:"measured_only"`
}

type workAccumulator struct {
	metrics                     *NativeWork
	requests, operations, usage map[string]bool
}

func accumulator(n *NativeWork) *workAccumulator {
	return &workAccumulator{n, map[string]bool{}, map[string]bool{}, map[string]bool{}}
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
// completion. Sum parallel worker effort, never parent wall time. Delta
// events and single-child cumulative counters are intentionally disjoint.
const taskWorkQuery = `WITH linked AS (` + currentWorkLinks + `),
 work AS (
 SELECT a.*,x.operation_id,x.duration_ms,x.usage_id,x.child_session_id
 FROM linked a JOIN native_executions x ON x.evidence_id=a.evidence_id AND x.source_id=a.source_id AND x.source_generation=a.source_generation
 WHERE a.harness='hermes' AND x.completed_ms>=?1 AND x.completed_ms<?2
 UNION ALL
 SELECT a.*,t.id,t.ended_ms-t.started_ms,NULL,t.session_id FROM linked a JOIN turns t ON t.id=a.turn_id AND t.session_id=a.session_id
 WHERE a.harness='codex' AND t.status='completed' AND t.started_ms>0 AND t.ended_ms>=t.started_ms AND t.ended_ms>=?1 AND t.ended_ms<?2
 AND NOT EXISTS (SELECT 1 FROM observations o WHERE o.turn_id=t.id AND o.role='user' AND o.id<>a.evidence_id)
 UNION ALL SELECT a.*,NULL,NULL,NULL,NULL FROM linked a WHERE a.timestamp_ms>=?1 AND a.timestamp_ms<?2)
 SELECT w.scope_id,w.evidence_id,w.task_id,w.operation_id,w.duration_ms,u.id,u.input_tokens,u.cached_tokens,u.cache_write_tokens,u.output_tokens,u.reasoning_tokens
 FROM work w LEFT JOIN usage_events u ON u.source_id=w.source_id AND u.session_id=w.child_session_id
 AND ((w.harness='hermes' AND u.id=w.usage_id AND u.scope_kind='session' AND u.semantics='cumulative')
 OR (w.harness='codex' AND u.turn_id=w.operation_id AND u.semantics='delta'))`

func (s *Store) taskWork(ctx context.Context, tx *sql.Tx, lo, hi int64) (*TaskWorkReport, error) {
	rows, e := tx.QueryContext(ctx, taskWorkQuery, lo, hi)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := &TaskWorkReport{Tasks: map[string]*NativeWork{}, MeasuredOnly: true}
	total := accumulator(&out.Total)
	byTask := map[string]*workAccumulator{}
	for rows.Next() {
		var scope, ev, task string
		var op, usage sql.NullString
		var dur, in, cached, write, output, reason sql.NullInt64
		if e = rows.Scan(&scope, &ev, &task, &op, &dur, &usage, &in, &cached, &write, &output, &reason); e != nil {
			return nil, e
		}
		override := s.ScopedID("port-override-v4", scope, ev)
		var choice string
		err := tx.QueryRowContext(ctx, "SELECT choice_id FROM attribution_overrides WHERE context_id=? AND candidate_id=?", override, s.ScopedID("port-candidate-v4", ev, task)).Scan(&choice)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil && choice != task {
			continue
		}
		if byTask[task] == nil {
			out.Tasks[task] = &NativeWork{}
			byTask[task] = accumulator(out.Tasks[task])
		}
		for _, a := range []*workAccumulator{total, byTask[task]} {
			m := a.metrics
			if !a.requests[ev] {
				a.requests[ev] = true
				m.Requests++
			}
			if op.Valid && !a.operations[op.String] {
				a.operations[op.String] = true
				m.Operations++
				if dur.Valid {
					m.Timed++
					if e = addMeasured(&m.Duration, dur); e != nil {
						return nil, e
					}
				}
			}
			if usage.Valid && !a.usage[usage.String] {
				a.usage[usage.String] = true
				m.TokenEvents++
				for dest, v := range map[**int64]sql.NullInt64{&m.Input: in, &m.Cached: cached, &m.CacheWrite: write, &m.Output: output, &m.Reasoning: reason} {
					if e = addMeasured(dest, v); e != nil {
						return nil, e
					}
				}
			}
		}
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	if len(out.Tasks) == 0 {
		return nil, nil
	}
	return out, nil
}
