//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

// A proof references an existing physical session counter. An optional
// anchor restricts the published measurement to one verified native response.
// Resolve every dependency against live, authorized links on each read.
type HermesSessionProof struct {
	SnapshotMS      int64
	AnchorTotal     int64
	AnchorOutput    int64
	CompressionOnly bool
	Session         string
	ClosedMS        int64
	Evidence        []string
	Proof           *HermesProof
}

// Normalize only publishable model identifiers and verify the exact counter
// partition before storing it. Unrecognized models remain unallocated.
func hermesModelCounters(proof *HermesProof) map[string][5]int64 {
	if len(proof.ByModel) == 0 {
		return nil
	}
	remaining := proof.Counters
	models := map[string][5]int64{}
	for raw, n := range proof.ByModel {
		model := modelName(raw)
		part := models[model]
		for i, value := range n {
			if value < 0 || value > remaining[i] {
				return nil
			}
			remaining[i] -= value
			part[i] += value
		}
		if n[4] > n[3] {
			return nil
		}
		models[model] = part
	}
	if remaining != [5]int64{} {
		return nil
	}
	return models
}

func saveHermesSessions(ctx context.Context, tx *sql.Tx, id string, generation int64, requests map[string]string, sessions []HermesSessionProof) error {
	// A compressed physical session may have no local observation. Refresh
	// its proof when its real owner is reconciled in this generation.
	if len(requests) > 0 {
		keys, err := json.Marshal(requests)
		if err != nil {
			return err
		}
		if _, e := tx.ExecContext(ctx, `WITH refreshed AS (SELECT key AS ev,value AS sid FROM json_each(?1))
 DELETE FROM hermes_session_proofs WHERE usage_id IN (
 SELECT u.id FROM usage_events u JOIN hermes_session_proofs p ON p.usage_id=u.id
 WHERE u.source_id=?2 AND (u.session_id IN (SELECT sid FROM refreshed)
 OR EXISTS(SELECT 1 FROM json_each(p.evidence) dep WHERE dep.value IN (SELECT ev FROM refreshed))))`, string(keys), id); e != nil {
			return e
		}
	}
	return writeHermesSessionProofs(ctx, tx, id, generation, requests, sessions)
}

func writeHermesSessionProofs(ctx context.Context, tx *sql.Tx, id string, generation int64, requests map[string]string, sessions []HermesSessionProof) error {
	for _, v := range sessions {
		local := false
		for _, ev := range v.Evidence {
			if requests[ev] == "" || !digest(ev) {
				return ErrConflict
			}
			local = local || requests[ev] == v.Session
		}
		deps, e := json.Marshal(v.Evidence)
		if e != nil {
			return e
		}
		if !local && v.CompressionOnly && len(v.Evidence) > 0 {
			// Native chain proof plus a current parent span in this exact
			// closed physical session. A timestamp alone cannot create a proof.
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM source_sessions s JOIN instruction_spans i ON s.source_id=i.source_id
 WHERE s.source_id=? AND s.session_id=? AND s.status='completed' AND s.ended_ms=?
 AND i.generation=? AND i.start_ms>=s.started_ms AND i.end_ms<=s.ended_ms
 AND i.end_ms>i.start_ms AND i.basis<>'background-tool' AND i.usage_id IS NULL AND i.evidence_id IN (SELECT value FROM json_each(?)))`,
				id, v.Session, v.ClosedMS, generation, string(deps)).Scan(&local); err != nil {
				return err
			}
			// An absent span or native close withholds this counter only.
			if !local {
				continue
			}
		}
		if !local || (v.ClosedMS <= 0) == (v.SnapshotMS <= 0) || v.Proof == nil {
			return ErrConflict
		}
		var anchorTotal, anchorOutput any
		if v.AnchorTotal != 0 {
			if v.AnchorTotal <= v.AnchorOutput || v.AnchorOutput < 0 || v.SnapshotMS <= 0 ||
				len(v.Evidence) != 1 || v.CompressionOnly || modelName(v.Proof.Model) == "" {
				return ErrConflict
			}
			anchorTotal, anchorOutput = v.AnchorTotal, v.AnchorOutput
		}
		usage, e := bindHermesUsage(ctx, tx, id, v.Session, v.Proof)
		if e != nil {
			return e
		}
		if usage == "" {
			continue
		}
		models, err := json.Marshal(hermesModelCounters(v.Proof))
		if err != nil {
			return err
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO hermes_session_proofs(usage_id,generation,closed_ms,evidence,snapshot_ms,model_counters,anchor_total,anchor_output)
 VALUES(?,?,?,?,nullif(?,0),?,?,?) ON CONFLICT(usage_id) DO UPDATE SET generation=excluded.generation,
 closed_ms=excluded.closed_ms,evidence=excluded.evidence,snapshot_ms=excluded.snapshot_ms,model_counters=excluded.model_counters,
 anchor_total=excluded.anchor_total,anchor_output=excluded.anchor_output
 WHERE excluded.anchor_total IS NULL OR hermes_session_proofs.anchor_total IS NOT NULL`, usage, generation,
			v.ClosedMS, string(deps), v.SnapshotMS, string(models), anchorTotal, anchorOutput); e != nil {
			return e
		}
	}
	return nil
}

// RefreshHermesSessionUsage saves only complete proofs from a verified
// automatic collection snapshot. Previously verified receipts survive an
// inconclusive re-read, and are still checked against live ownership on export.
func (s *Store) RefreshHermesSessionUsage(ctx context.Context, id string, cursor CursorState, requests map[string]string, proofs ...HermesSessionProof) error {
	if len(proofs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var valid int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM sources WHERE source_id=? AND harness='hermes'
 AND status='complete' AND generation=? AND source_size=? AND offset=? AND fingerprint=? AND source_identity=?`,
		id, cursor.Generation, cursor.SourceSize, cursor.Offset, cursor.Fingerprint, cursor.SourceIdentity).Scan(&valid)
	if err != nil {
		return ErrConflict
	}
	if err := writeHermesSessionProofs(ctx, tx, id, cursor.Generation, requests, proofs); err != nil {
		return err
	}
	return tx.Commit()
}

// Never accept a partial set of owners. A revoked dependency, shared
// request or an override must not silently turn mixed work into single-task
// usage. A counter already allocated at finer granularity takes precedence.
const hermesOwners = `WITH linked AS (` + currentWorkLinks + ` AND s.harness='hermes' AND (?1='' OR d.scope_id=?1))
 SELECT a.scope_id,a.evidence_id,a.task_id,a.session_id,a.timestamp_ms,
 EXISTS(SELECT 1 FROM usage_events u WHERE u.source_id=a.source_id AND u.session_id=a.session_id AND u.scope_kind='session'
 AND u.semantics='cumulative' AND (u.input_tokens>0 OR u.cached_tokens>0 OR u.cache_write_tokens>0 OR u.output_tokens>0)),
 EXISTS(SELECT 1 FROM instruction_spans i WHERE i.source_id=a.source_id AND i.generation=a.source_generation
 AND i.evidence_id=a.evidence_id AND i.usage_id IS NOT NULL)
 FROM linked a`

const hermesSessions = `SELECT u.id,u.session_id,coalesce(p.snapshot_ms,p.closed_ms),p.snapshot_ms IS NOT NULL,p.evidence,u.input_tokens,u.cached_tokens,
 u.cache_write_tokens,u.output_tokens,u.reasoning_tokens,coalesce(u.model,''),p.model_counters,p.anchor_total,p.anchor_output,
 EXISTS(SELECT 1 FROM source_sessions ss JOIN instruction_spans i ON ss.source_id=i.source_id
 WHERE ss.source_id=u.source_id AND ss.session_id=u.session_id AND ss.status='completed' AND ss.ended_ms=p.closed_ms
 AND i.generation=p.generation AND i.start_ms>=ss.started_ms AND i.end_ms<=ss.ended_ms
 AND i.end_ms>i.start_ms AND i.basis<>'background-tool' AND i.usage_id IS NULL AND i.evidence_id IN (SELECT value FROM json_each(p.evidence)))
 FROM hermes_session_proofs p JOIN usage_events u ON u.id=p.usage_id
 JOIN sources s ON s.source_id=u.source_id AND s.generation=p.generation AND s.harness='hermes' AND s.status='complete'
 WHERE u.scope_kind='session' AND u.semantics='cumulative'
 AND NOT EXISTS(SELECT 1 FROM native_executions n WHERE n.child_session_id=u.session_id OR n.usage_id=u.id)
 AND NOT EXISTS(SELECT 1 FROM instruction_spans i WHERE i.usage_id=u.id)
 AND NOT EXISTS(SELECT 1 FROM usage_events z WHERE z.session_id=u.session_id AND z.id<>u.id)
 ORDER BY p.closed_ms,u.id`

func (s *Store) addHermesSessions(ctx context.Context, tx *sql.Tx, lo, hi int64, scope string, out *TaskWorkReport, total *workAccumulator, byAgent, byTask map[string]*workAccumulator, publication ...*PublicationWork) error {
	rows, e := tx.QueryContext(ctx, hermesOwners, scope)
	if e != nil {
		return e
	}
	defer rows.Close()
	type owner struct{ scope, task, session string }
	owners := map[string]owner{}
	pending := map[owner]bool{}
	observedBills := map[string]string{}
	allocated := map[string]bool{}
	for rows.Next() {
		var ev string
		var at int64
		var o owner
		var billed, observed bool
		if e = rows.Scan(&o.scope, &ev, &o.task, &o.session, &at, &observed, &billed); e != nil {
			return e
		}
		blocked, err := s.workBlocked(ctx, tx, o.scope, ev, o.task)
		if err != nil {
			return err
		}
		if old, ok := owners[ev]; blocked || ok && old != o {
			owners[ev] = owner{}
		} else {
			owners[ev] = o
		}
		if blocked {
			continue
		}
		if observed {
			observedBills[ev] = o.session
		}
		if billed {
			allocated[o.session] = true
		}
		if at >= lo && at < hi {
			pending[o] = true
		}
	}
	if e = rows.Err(); e != nil || len(owners) == 0 {
		return e
	}
	rows, e = tx.QueryContext(ctx, hermesSessions)
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var usage, sid, raw, model, modelCounters string
		var at int64
		var in, read, write, output, reason, anchorTotal, anchorOutput sql.NullInt64
		var resumed, snapshot bool
		if e = rows.Scan(&usage, &sid, &at, &snapshot, &raw, &in, &read, &write, &output, &reason, &model, &modelCounters, &anchorTotal, &anchorOutput, &resumed); e != nil {
			return e
		}
		var deps []string
		if e = json.Unmarshal([]byte(raw), &deps); e != nil {
			return e
		}
		var verified owner
		local := resumed && len(deps) > 0
		for _, ev := range deps {
			o := owners[ev]
			if o.task == "" || verified.task != "" && (verified.task != o.task || verified.scope != o.scope) {
				local = false
				break
			}
			verified = o
			local = local || o.session == sid
		}
		if !local || allocated[sid] || total.usage[usage] {
			continue
		}
		if !anchorTotal.Valid {
			allocated[sid] = true
		}
		// The native close or latest proven billing update belongs to exactly one half-open reporting window. A
		// session has no request ordinal, operation, duration or display interval.
		if at < lo || at >= hi {
			continue
		}
		task := verified.task
		if byTask[task] == nil {
			out.Tasks[task] = &NativeWork{}
			byTask[task] = accumulator(out.Tasks[task])
		}
		if byAgent["hermes"] == nil {
			out.Agents["hermes"] = &NativeWork{}
			byAgent["hermes"] = accumulator(out.Agents["hermes"])
		}
		sample := &WorkSample{Basis: "hermes-session", Agent: "hermes", Scope: verified.scope, Tasks: []string{task}, At: at, End: at}
		if snapshot {
			sample.Basis = "hermes-session-snapshot"
		}
		tokens, err := tokenTotal("hermes", in, read, write, &output, reason, sql.NullInt64{})
		if anchorTotal.Valid {
			// Preserve only the buckets actually measured by this response.
			in, read, write, reason = sql.NullInt64{}, sql.NullInt64{}, sql.NullInt64{}, sql.NullInt64{}
			tokens, output = anchorTotal, anchorOutput
		}
		if err != nil {
			return err
		}
		if model = modelName(model); model == "" {
			model = "unknown"
		}
		var breakdown map[string][5]int64
		if e = json.Unmarshal([]byte(modelCounters), &breakdown); e != nil {
			return e
		}
		totals := []*NativeWork{&out.Total, out.Agents["hermes"], out.Tasks[task], &sample.NativeWork}
		for _, m := range totals {
			m.SessionUsage++
			if e = m.addTokens(tokens, in, read, write, output, reason); e != nil {
				return e
			}
		}
		parts := map[string][6]sql.NullInt64{model: {in, read, write, output, reason, tokens}}
		if !anchorTotal.Valid && len(breakdown) > 0 {
			parts = make(map[string][6]sql.NullInt64, len(breakdown))
			for name, n := range breakdown {
				if name == "" {
					name = "unknown"
				}
				var counters [6]sql.NullInt64
				for i, value := range n {
					counters[i] = sql.NullInt64{Int64: value, Valid: true}
				}
				counters[5], e = tokenTotal("hermes", counters[0], counters[1], counters[2], &counters[3], counters[4], sql.NullInt64{})
				if e != nil {
					return e
				}
				parts[name] = counters
			}
		}
		for i, name := range slices.Sorted(maps.Keys(parts)) {
			c := parts[name]
			for _, m := range totals {
				if e = m.model(name).addTokens(c[5], c[0], c[1], c[2], c[3], c[4]); e != nil {
					return e
				}
			}
			if len(publication) != 0 {
				id := usage
				if i > 0 {
					id = s.ScopedID("hermes-session-model-usage", usage, name)
				}
				for _, ev := range deps {
					publication[0].recordMeasurement("session_usage", id, sample.Basis, ev, task, name, at, sql.NullInt64{}, c)
				}
				if i > 0 {
					publication[0].Measurements[[2]string{"session_usage", id}].SessionGroup = usage
				}
			}
		}
		total.usage[usage] = true
		out.Samples = append(out.Samples, sample)
	}
	if e = rows.Err(); e != nil {
		return e
	}
	if len(publication) != 0 {
		for ev, session := range observedBills {
			if req := publication[0].Requests[ev]; req != nil && !allocated[session] {
				req.ParentUsagePending = true
			}
		}
	}
	unknown := map[string]bool{}
	for o := range pending {
		if !allocated[o.session] && out.Tasks[o.task] != nil {
			unknown[o.session] = true
			out.Tasks[o.task].UnknownSessions++
		}
	}
	if a := out.Agents["hermes"]; a != nil {
		a.UnknownSessions = len(unknown)
		out.Total.UnknownSessions = len(unknown)
	}
	return nil
}
