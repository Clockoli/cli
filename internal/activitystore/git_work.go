//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"

	"github.com/Clockoli/cli/internal/agentrecord"
)

func (p *PublicationWork) recordRequest(ev, agent, task string, at int64) {
	r := p.Requests[ev]
	if r == nil {
		r = &PublicationRequest{Agent: agent, Observed: at, Tasks: map[string]bool{}}
		p.Requests[ev] = r
	}
	r.Tasks[task] = true
}
func (p *PublicationWork) recordMeasurement(kind, id, basis, ev, task, model string, at int64, duration sql.NullInt64, counters [6]sql.NullInt64) {
	key := [2]string{kind, id}
	m := p.Measurements[key]
	if m == nil {
		m = &PublicationMeasurement{Kind: kind, Basis: basis, At: at, Requests: map[string]bool{}, Tasks: map[string]bool{}}
		p.Measurements[key] = m
		if model != "unknown" {
			m.Model = model
		}
		if duration.Valid {
			m.Duration = &duration.Int64
		}
		for i, v := range counters {
			if v.Valid {
				n := v.Int64
				m.Counters[i] = &n
			}
		}
	}
	m.Requests[ev] = true
	m.Tasks[task] = true
}

// GitPublicationWork runs the same resource accounting in one read-only
// transaction. Missing source proofs only withhold work; explicit negatives
// and manual rejections are supplied separately for Git tombstone decisions.
func (s *Store) GitPublicationWork(ctx context.Context, scope string, to int64) (PublicationWork, error) {
	p := PublicationWork{Requests: map[string]*PublicationRequest{}, Measurements: map[[2]string]*PublicationMeasurement{}, Unrelated: map[string]bool{}, Rejected: map[string][]string{}, Assigned: map[string][]string{}, Sessions: map[string]string{}}
	if !digest(scope) || to <= 0 {
		return p, ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	report, err := s.taskWork(ctx, tx, 0, to, scope, &p)
	if err != nil {
		return p, err
	}
	if report != nil {
		p.Total = report.Total
		p.Tasks = report.Tasks
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.evidence_id,m.model FROM instruction_models m
 JOIN sources s ON s.source_id=m.source_id AND s.generation=m.generation
 WHERE EXISTS (SELECT 1 FROM reconciliation_publications p
 WHERE p.scope_id=? AND p.evidence_id=m.evidence_id AND p.retired=0)`, scope)
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var evidence, model string
		if err = rows.Scan(&evidence, &model); err != nil {
			rows.Close()
			return p, err
		}
		if request := p.Requests[evidence]; request != nil {
			request.PrimaryModel = modelName(model)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return p, err
	}

	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT p.evidence_id
 FROM reconciliation_publications p JOIN reconciliation_active_engines a
 ON p.scope_id=a.scope_id AND p.evidence_id=a.evidence_id AND p.model_id=a.model_id
 AND p.prompt_version=a.prompt_version AND p.algorithm_version=a.algorithm_version
 WHERE p.scope_id=? AND p.retired=0 AND p.semantic_state='unrelated'
 AND NOT EXISTS(SELECT 1 FROM manual_decisions m WHERE m.obs_id=p.evidence_id AND m.action='confirm')`, scope)
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var ev string
		if err = rows.Scan(&ev); err != nil {
			rows.Close()
			return p, err
		}
		p.Unrelated[ev] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return p, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT m.obs_id,m.task_id FROM manual_decisions m
 JOIN reconciliation_publications p ON m.obs_id=p.evidence_id WHERE p.scope_id=? AND m.action='reject'
 UNION SELECT DISTINCT m.obs_id,l.task_id FROM manual_decisions m
 JOIN reconciliation_decisions d ON d.evidence_id=m.obs_id
 JOIN reconciliation_links l ON l.decision_id=d.id WHERE d.scope_id=? AND m.action='confirm' AND l.task_id<>m.task_id`, scope, scope)
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var ev, task string
		if err = rows.Scan(&ev, &task); err != nil {
			rows.Close()
			return p, err
		}
		p.Rejected[ev] = append(p.Rejected[ev], task)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return p, err
	}
	if err = gitPublicationCoverage(ctx, tx, scope, &p); err != nil {
		return p, err
	}
	var hasOverrides bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM attribution_overrides)").Scan(&hasOverrides); err != nil {
		return p, err
	}
	if hasOverrides {
		rows, err = tx.QueryContext(ctx, `SELECT DISTINCT d.evidence_id,l.task_id
   FROM reconciliation_decisions d JOIN reconciliation_links l ON d.id=l.decision_id WHERE d.scope_id=?`, scope)
		if err != nil {
			return p, err
		}
		defer rows.Close()
		for rows.Next() {
			var ev, task string
			if err = rows.Scan(&ev, &task); err != nil {
				return p, err
			}
			blocked, err := s.workBlocked(ctx, tx, scope, ev, task)
			if err != nil {
				return p, err
			}
			if blocked {
				p.Rejected[ev] = append(p.Rejected[ev], task)
			}
		}
		if err = rows.Err(); err != nil {
			return p, err
		}
	}
	// Preserve a previously verified request through partial resource
	// visibility, but respect a newer durable assignment when present.
	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT p.evidence_id,l.task_id FROM reconciliation_publications p
 JOIN reconciliation_active_engines a ON a.scope_id=p.scope_id AND a.evidence_id=p.evidence_id
    AND a.algorithm_version=p.algorithm_version AND a.model_id=p.model_id AND a.prompt_version=p.prompt_version
 JOIN reconciliation_decisions d ON d.scope_id=p.scope_id AND d.evidence_id=p.evidence_id AND d.context_id=p.context_id
    AND d.candidate_set_id=p.candidate_set_id AND d.algorithm_version=p.algorithm_version AND d.model_id=p.model_id AND d.prompt_version=p.prompt_version
 JOIN reconciliation_links l ON l.decision_id=d.id
 WHERE p.scope_id=? AND p.retired=0 AND p.semantic_state='assigned'`, scope)
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var ev, task string
		if err = rows.Scan(&ev, &task); err != nil {
			rows.Close()
			return p, err
		}
		p.Assigned[ev] = append(p.Assigned[ev], task)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return p, err
	}
	var explicit []string
	for id := range p.Unrelated {
		explicit = append(explicit, id)
	}
	for id := range p.Rejected {
		if !p.Unrelated[id] {
			explicit = append(explicit, id)
		}
	}
	for id := range p.Assigned {
		if _, known := p.Sessions[id]; !known && !p.Unrelated[id] && len(p.Rejected[id]) == 0 {
			explicit = append(explicit, id)
		}
	}
	if len(explicit) > 0 {
		raw, _ := json.Marshal(explicit)
		rows, err = tx.QueryContext(ctx, `SELECT id,coalesce(session_id,'') FROM observations WHERE id IN (SELECT value FROM json_each(?))`, string(raw))
		if err != nil {
			return p, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, session string
			if err = rows.Scan(&id, &session); err != nil {
				return p, err
			}
			p.Sessions[id] = session
		}
		if err = rows.Err(); err != nil {
			return p, err
		}
	}
	if err = attachNativeReasoning(ctx, tx, &p); err != nil {
		return p, err
	}

	return p, nil
}

func attachNativeReasoning(ctx context.Context, tx *sql.Tx, work *PublicationWork) error {
	rows, err := tx.QueryContext(ctx, `SELECT n.kind,n.identity,n.model,n.effort,n.evidence FROM native_reasoning n
 JOIN sources s ON s.source_id=n.source_id AND s.generation=n.generation AND s.status='complete'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type key struct{ kind, identity string }
	settings := map[key]NativeReasoning{}
	conflicts := map[key]bool{}
	for rows.Next() {
		var row NativeReasoning
		if err := rows.Scan(&row.Kind, &row.Identity, &row.Model, &row.Config.Effort, &row.Config.Evidence); err != nil {
			return err
		}
		k := key{row.Kind, row.Identity}
		if prev, exists := settings[k]; exists && prev != row {
			conflicts[k] = true
		}
		settings[k] = row
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for k, row := range settings {
		if conflicts[k] || !row.Config.Valid() || !agentrecord.ValidModel(row.Model) {
			continue
		}
		if k.kind == "request" {
			if r := work.Requests[k.identity]; r != nil && (r.PrimaryModel == "" || r.PrimaryModel == row.Model) {
				r.Reasoning = &row
			}
		} else if m := work.Measurements[[2]string{k.kind, k.identity}]; m != nil && m.Model == row.Model {
			m.Reasoning = &row.Config
		}
	}
	rows.Close()
	retained, err := tx.QueryContext(ctx, `SELECT n.kind,n.identity,n.model,n.effort,n.evidence,coalesce(o.session_id,'')
 FROM native_reasoning n JOIN sources s ON s.source_id=n.source_id AND s.harness='codex' AND s.status='missing' AND s.generation=n.generation
 JOIN native_reasoning_cursors c ON c.source_id=s.source_id AND c.generation=s.generation AND c.fingerprint=s.fingerprint
 LEFT JOIN observations o ON n.kind='request' AND o.id=n.identity AND o.source_id=s.source_id`)
	if err != nil {
		return err
	}
	defer retained.Close()
	for retained.Next() {
		var row NativeReasoning
		if err := retained.Scan(&row.Kind, &row.Identity, &row.Model, &row.Config.Effort, &row.Config.Evidence, &row.Session); err != nil {
			return err
		}
		if row.Config.Valid() && agentrecord.ValidModel(row.Model) {
			work.RetainedReasoning = append(work.RetainedReasoning, row)
		}
	}
	if err := retained.Err(); err != nil {
		return err
	}
	retained.Close()
	// An already published worker can outlive a collection generation.
	// Its exact, native close and stable measurement identity permit a
	// metadata-only update. The publisher still checks the task and model.
	workers, err := tx.QueryContext(ctx, `SELECT n.kind,n.identity,n.model,n.effort,n.evidence,x.completed_ms
 FROM native_reasoning n JOIN sources s ON s.source_id=n.source_id AND s.harness='hermes' AND s.status='complete' AND s.generation=n.generation
 JOIN native_executions x ON x.source_id=n.source_id AND x.operation_id=n.identity WHERE n.kind='operation'
 UNION ALL
 SELECT n.kind,n.identity,n.model,n.effort,n.evidence,x.completed_ms
 FROM native_reasoning n JOIN sources s ON s.source_id=n.source_id AND s.harness='hermes' AND s.status='complete' AND s.generation=n.generation
 JOIN native_executions x ON x.source_id=n.source_id AND x.usage_id=n.identity WHERE n.kind='usage'`)
	if err != nil {
		return err
	}
	defer workers.Close()
	for workers.Next() {
		var row NativeReasoning
		if err := workers.Scan(&row.Kind, &row.Identity, &row.Model, &row.Config.Effort, &row.Config.Evidence, &row.At); err != nil {
			return err
		}
		if row.Config.Valid() && agentrecord.ValidModel(row.Model) {
			work.RetainedReasoning = append(work.RetainedReasoning, row)
		}
	}
	if err := workers.Err(); err != nil {
		return err
	}

	return nil
}

// GitWorkRevision observes stored reconciliation and measurement dependencies
// without walking native histories or serializing historical records. Cursor
// offsets and churn in scan generations are omitted where the same verified
// observation, proof and measurement remain in place.
func (s *Store) GitWorkRevision(ctx context.Context) (string, error) {
	tx, e := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	prefix := `WITH published AS (
  SELECT p.evidence_id,p.source_id,p.scope_id FROM reconciliation_publications p
  WHERE p.semantic_state='assigned' AND p.retired=0
 ), sessions AS (
  SELECT DISTINCT o.session_id FROM observations o JOIN published p ON p.evidence_id=o.id
  UNION SELECT DISTINCT n.child_session_id FROM native_executions n JOIN published p ON p.evidence_id=n.evidence_id
 ), selected_sources AS (SELECT DISTINCT source_id FROM published)`
	queries := []string{
		`SELECT json_array(n.kind,n.identity,n.model,n.effort,n.evidence)
  FROM native_reasoning n JOIN sources s ON s.source_id=n.source_id AND s.generation=n.generation
 LEFT JOIN native_reasoning_cursors c ON c.source_id=s.source_id AND c.generation=s.generation AND c.fingerprint=s.fingerprint
 WHERE s.status='complete' OR s.status='missing' AND c.source_id IS NOT NULL ORDER BY 1`,

		`SELECT json_array(p.scope_id,p.evidence_id,p.candidate_set_id,p.context_id,p.version,p.semantic_state,p.retired)
   FROM reconciliation_publications p ORDER BY 1`,
		`SELECT json_array(a.scope_id,a.evidence_id,a.algorithm_version,a.model_id,a.prompt_version)
   FROM reconciliation_active_engines a ORDER BY 1`,
		`SELECT json_array(d.evidence_id,l.task_id,a.revision,l.task_revision)
   FROM reconciliation_links l JOIN reconciliation_decisions d ON d.id=l.decision_id JOIN attribution_tasks a ON a.id=l.task_id ORDER BY 1`,
		`SELECT json_array(obs_id,task_id,action) FROM manual_decisions ORDER BY 1`,
		`SELECT json_array(context_id,candidate_id,choice_id) FROM attribution_overrides ORDER BY 1`,
		prefix + ` SELECT json_array(o.id,o.session_id,o.turn_id,o.node_id,o.role,o.kind,o.timestamp_ms,o.completed_ms)
   FROM observations o WHERE o.session_id IN sessions ORDER BY 1`,
		prefix + ` SELECT json_array(s.source_id,s.source_identity,s.status)
   FROM sources s WHERE s.source_id IN selected_sources ORDER BY 1`,
		prefix + ` SELECT json_array(m.evidence_id,m.model,s.generation=m.generation)
   FROM instruction_models m JOIN reconciliation_publications p ON p.evidence_id=m.evidence_id AND p.retired=0 JOIN sources s ON s.source_id=m.source_id ORDER BY 1`,

		prefix + ` SELECT json_array(t.session_id,t.id,t.started_ms,t.ended_ms,t.status)
   FROM turns t WHERE t.session_id IN sessions ORDER BY 1`,
		prefix + ` SELECT json_array(x.operation_id,x.evidence_id,x.completed_ms,x.duration_ms,x.usage_id,x.derived,x.child_session_id,s.generation=x.source_generation)
   FROM native_executions x JOIN published p ON p.evidence_id=x.evidence_id JOIN sources s ON s.source_id=x.source_id ORDER BY 1`,
		prefix + ` SELECT json_array(i.operation_id,i.evidence_id,i.start_ms,i.end_ms,i.usage_id,i.basis,i.first_offset,i.last_offset,s.generation=i.generation,i.model,
       r.interrupted,r.dependencies)
   FROM instruction_spans i JOIN published p ON p.evidence_id=i.evidence_id JOIN sources s ON s.source_id=i.source_id
   LEFT JOIN codex_turn_proofs r ON r.source_id=i.source_id AND r.operation_id=i.operation_id ORDER BY 1`,
		prefix + ` SELECT json_array(r.response_id,r.operation_id,r.input_tokens,r.cached_tokens,r.cache_write_tokens,r.output_tokens,r.reasoning_tokens,r.model)
   FROM codex_responses r JOIN instruction_spans i ON i.operation_id=r.operation_id AND i.source_id=r.source_id JOIN published p ON p.evidence_id=i.evidence_id ORDER BY 1`,
		prefix + ` SELECT json_array(u.id,u.session_id,u.turn_id,u.timestamp_ms,u.semantics,u.scope_id,u.scope_kind,u.ordinal,u.input_tokens,u.cached_tokens,u.cache_write_tokens,
       u.output_tokens,u.reasoning_tokens,u.model,u.native_total)
   FROM usage_events u WHERE u.session_id IN sessions
   OR u.scope_kind='owner' AND u.source_id IN selected_sources ORDER BY 1`,
		`SELECT json_array(p.usage_id,p.closed_ms,p.evidence,p.snapshot_ms,p.generation=s.generation,u.input_tokens,u.cached_tokens,u.cache_write_tokens,
     u.output_tokens,u.reasoning_tokens,u.model,p.model_counters,p.anchor_total,p.anchor_output) FROM hermes_session_proofs p JOIN usage_events u ON u.id=p.usage_id JOIN sources s ON s.source_id=u.source_id ORDER BY 1`,
		`SELECT json_array(p.decision_id,p.size,p.fingerprint) FROM codex_append_proofs p
    JOIN reconciliation_links l ON l.decision_id=p.decision_id ORDER BY 1`,
	}
	h := sha256.New()
	io.WriteString(h, "agent-lifecycle-v1\x00")
	for _, q := range queries {
		rows, err := tx.QueryContext(ctx, q)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var v string
			if err = rows.Scan(&v); err != nil {
				rows.Close()
				return "", err
			}
			io.WriteString(h, v)
			io.WriteString(h, "\n")
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return "", err
		}
		io.WriteString(h, "\x00")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func gitPublicationCoverage(ctx context.Context, tx *sql.Tx, scope string, p *PublicationWork) error {
	p.Exclusions = map[string]int{}
	err := tx.QueryRowContext(ctx, `SELECT
  (SELECT count(*) FROM reconciliation_decisions d WHERE d.scope_id=?1),
  (SELECT count(*) FROM reconciliation_links l JOIN reconciliation_decisions d ON d.id=l.decision_id WHERE d.scope_id=?1),
  (SELECT count(DISTINCT o.session_id) FROM observations o JOIN reconciliation_publications p ON p.evidence_id=o.id WHERE p.scope_id=?1 AND p.retired=0)`, scope).
		Scan(&p.DecisionRows, &p.LinksSeen, &p.SessionsSeen)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `WITH chosen AS (
 SELECT p.*, row_number() OVER (PARTITION BY p.evidence_id ORDER BY a.evidence_id IS NOT NULL DESC,p.version DESC,p.algorithm_version,p.model_id,p.prompt_version) AS priority
 FROM reconciliation_publications p LEFT JOIN reconciliation_active_engines a
 ON a.scope_id=p.scope_id AND a.evidence_id=p.evidence_id AND a.algorithm_version=p.algorithm_version AND a.model_id=p.model_id AND a.prompt_version=p.prompt_version
 WHERE p.scope_id=? AND p.retired=0
 )
 SELECT p.evidence_id,p.semantic_state,coalesce(s.status,'unavailable')
 FROM chosen p LEFT JOIN sources s ON s.source_id=p.source_id WHERE p.priority=1`, scope)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, state, source string
		if err = rows.Scan(&id, &state, &source); err != nil {
			return err
		}
		p.RequestsSeen++
		if p.Requests[id] != nil {
			continue
		}
		p.Excluded++
		switch state {
		case "assigned":
			if source == "complete" {
				state = "assignment_without_current_proof"
			} else {
				state = "assigned_source_" + source
			}
		case "legacy_unknown", "unrelated", "unresolved", "technical_failure":
		default:
			state = "no_confirmed_assignment"
		}
		p.Exclusions[state]++
	}
	if p.RequestsSeen-p.Excluded != len(p.Requests) {
		return errors.New("inconsistent publication scope")
	}
	return rows.Err()
}
