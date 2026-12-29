//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"

	"github.com/Clockoli/cli/internal/agentrecord"
)

func (s *Store) NativeReasoningCurrent(ctx context.Context, id string, cursor CursorState) (bool, error) {
	var current bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM native_reasoning_cursors
 WHERE source_id=? AND generation=? AND fingerprint=?)`, id, cursor.Generation, cursor.Fingerprint).Scan(&current)
	return current, err
}

func (s *Store) SaveNativeReasoning(ctx context.Context, id string, cursor CursorState, rows []NativeReasoning) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeNativeReasoning(ctx, tx, id, cursor, rows); err != nil {
		return err
	}
	return tx.Commit()
}

func writeNativeReasoning(ctx context.Context, tx *sql.Tx, id string, cursor CursorState, rows []NativeReasoning) error {
	var harness string
	err := tx.QueryRowContext(ctx, `SELECT harness FROM sources WHERE source_id=? AND status=?
 AND generation=? AND offset=? AND source_size=? AND fingerprint=? AND source_identity=?`,
		id, cursor.Status, cursor.Generation, cursor.Offset, cursor.SourceSize, cursor.Fingerprint, cursor.SourceIdentity).Scan(&harness)
	if err != nil || cursor.Offset != cursor.SourceSize ||
		(cursor.Status != "complete" || harness != "codex" && harness != "claude" && harness != "hermes") &&
			(cursor.Status != "missing" || harness != "codex") {
		return ErrConflict
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM native_reasoning WHERE source_id=?", id); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO native_reasoning VALUES(?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	evidenceKind := map[string]string{"codex": agentrecord.TurnContext, "claude": agentrecord.APIRequest, "hermes": agentrecord.WorkerLaunch}
	for _, r := range rows {
		if !digest(r.Identity) || (r.Kind != "request" && r.Kind != "operation" && r.Kind != "usage") ||
			!agentrecord.ValidModel(r.Model) || !r.Config.Valid() ||
			r.Config.Evidence != evidenceKind[harness] || harness == "hermes" && r.Kind == "request" {
			return ErrConflict
		}
		if _, err = stmt.ExecContext(ctx, id, cursor.Generation, r.Kind, r.Identity, r.Model, r.Config.Effort, r.Config.Evidence); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO native_reasoning_cursors VALUES(?,?,?)
 ON CONFLICT(source_id) DO UPDATE SET generation=excluded.generation,fingerprint=excluded.fingerprint`, id, cursor.Generation, cursor.Fingerprint)
	return err
}

// RetainedCodexReasoningRequests identifies observations for a missing
// source. This is a read-only locator for an authenticated archival replay;
// its output cannot create an attribution or a measurement.
func (s *Store) RetainedCodexReasoningRequests(ctx context.Context, id string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.session_id FROM observations o
 JOIN sources s ON s.source_id=o.source_id AND s.harness='codex' AND s.status='missing'
 WHERE o.source_id=? AND o.role='user' AND EXISTS (
 SELECT 1 FROM reconciliation_publications p WHERE p.evidence_id=o.id AND p.retired=0 AND p.semantic_state IN ('assigned','legacy_unknown'))`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var identity, session string
		if err := rows.Scan(&identity, &session); err != nil {
			return nil, err
		}
		out[identity] = session
	}
	return out, rows.Err()
}

// HermesReasoningTargets only exposes already proven worker ownership. A
// duplicate physical child cannot contribute effort to either projection.
func (s *Store) HermesReasoningTargets(ctx context.Context, id string, cursor CursorState) ([]NativeExecution, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT min(x.operation_id),x.child_session_id,min(x.usage_id),min(x.completed_ms)
 FROM native_executions x WHERE x.source_id=? AND x.source_generation<=?
 GROUP BY x.child_session_id HAVING count(*)=1`, id, cursor.Generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []NativeExecution
	for rows.Next() {
		var x NativeExecution
		if err := rows.Scan(&x.Operation, &x.Child, &x.Usage, &x.CompletedMS); err != nil {
			return nil, err
		}
		targets = append(targets, x)
	}
	return targets, rows.Err()
}
