//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
)

// The stage is a complete observation of [lo,hi), never of the whole store.
// Keep proofs inside this transaction. Deletion, a changed request or lost
// ownership must still trigger the normal cascade. A fresh worker completion
// does not change the request which launched it.
func retainWindowDecisions(ctx context.Context, tx *sql.Tx, id string, lo, hi int64, st StagedReplacement) error {
	_, err := tx.ExecContext(ctx, `CREATE TEMP TABLE unchanged_cases AS SELECT d.* FROM reconciliation_decisions d
 JOIN observations o ON o.id=d.evidence_id AND o.source_id=d.source_id
 JOIN sources s ON s.source_id=d.source_id AND s.type='sqlite' AND s.generation=d.source_generation
 AND s.fingerprint=d.source_fingerprint AND s.source_identity=d.source_identity
 AND s.offset=d.source_offset AND s.source_size=d.source_size
 JOIN reconciliation_publications p ON p.source_id=d.source_id AND p.evidence_id=d.evidence_id
 AND p.scope_id=d.scope_id AND p.algorithm_version=d.algorithm_version AND p.model_id=d.model_id
 AND p.prompt_version=d.prompt_version AND p.retired=0 AND p.context_id=d.context_id AND p.candidate_set_id=d.candidate_set_id
 LEFT JOIN stage_observations n ON n.source_id=o.source_id AND n.id=o.id
 WHERE d.source_id=?1 AND o.role='user' AND (
 (n.id IS NULL AND (o.timestamp_ms<?2 OR o.timestamp_ms>=?3)) OR
 (n.timestamp_ms=o.timestamp_ms AND n.kind=o.kind AND n.role=o.role AND n.session_id=o.session_id AND n.turn_id IS o.turn_id
 AND length(n.request_digest)=64 AND (n.request_digest=o.request_digest OR (o.request_digest IS NULL AND ?4))))`,
		id, lo, hi, st.Cursor.SourceIdentity == st.Base.SourceIdentity && st.Cursor.Fingerprint == st.Base.Fingerprint && st.Cursor.Offset == st.Base.Offset)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `CREATE TEMP TABLE unchanged_active AS SELECT DISTINCT a.* FROM reconciliation_active_engines a
 JOIN unchanged_cases d ON d.scope_id=a.scope_id AND d.evidence_id=a.evidence_id
 AND d.algorithm_version=a.algorithm_version AND d.model_id=a.model_id AND d.prompt_version=a.prompt_version`)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `CREATE TEMP TABLE unchanged_links AS SELECT l.* FROM unchanged_cases d JOIN reconciliation_links l ON l.decision_id=d.id`)
	return err
}

func restoreWindowDecisions(ctx context.Context, tx *sql.Tx, id string, lo, hi int64, st StagedReplacement) error {
	// Rebind only the current validation cursor. Preserve the candidate set,
	// invocation, evidence identity, manual choices, publication and usage.
	c := st.Cursor
	if _, err := tx.ExecContext(ctx, `UPDATE unchanged_cases SET source_generation=?,source_offset=?,source_fingerprint=?,source_size=?,source_identity=?`, c.Generation, c.Offset, c.Fingerprint, c.SourceSize, c.SourceIdentity); err != nil {
		return err
	}
	for _, q := range []string{`INSERT INTO reconciliation_decisions SELECT * FROM unchanged_cases`, `INSERT INTO reconciliation_links SELECT * FROM unchanged_links`,
		`INSERT OR IGNORE INTO reconciliation_active_engines SELECT * FROM unchanged_active`,
		`DROP TABLE unchanged_active`, `DROP TABLE unchanged_links`, `DROP TABLE unchanged_cases`} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	// Outside-window operations were not revisited. In-window operations are
	// revalidated by CollectLinkedHermes, including previously saved durations.
	for _, q := range []string{`UPDATE native_executions SET source_generation=?1 WHERE source_id=?2 AND source_generation=?3 AND evidence_id IN (SELECT id FROM observations WHERE source_id=?2 AND (timestamp_ms<?4 OR timestamp_ms>=?5))`,
		`UPDATE instruction_spans SET generation=?1 WHERE source_id=?2 AND generation=?3 AND evidence_id IN (SELECT id FROM observations WHERE source_id=?2 AND (timestamp_ms<?4 OR timestamp_ms>=?5))`,
		`UPDATE instruction_models SET generation=?1 WHERE source_id=?2 AND generation=?3 AND evidence_id IN (SELECT id FROM observations WHERE source_id=?2 AND (timestamp_ms<?4 OR timestamp_ms>=?5))`} {
		if _, err := tx.ExecContext(ctx, q, c.Generation, id, st.Base.Generation, lo, hi); err != nil {
			return err
		}
	}
	return nil
}

// Upgrading a ledger can bind an older proof only through a complete,
// identical window. Otherwise the normal native replay must validate it.
func (s *Store) NeedsWindowProofs(ctx context.Context, id string, lo, hi int64) (bool, error) {
	var needed bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM reconciliation_decisions d JOIN observations o ON d.evidence_id=o.id WHERE d.source_id=? AND o.role='user' AND o.request_digest IS NULL AND o.timestamp_ms>=? AND o.timestamp_ms<?)`, id, lo, hi).Scan(&needed)
	return needed, err
}
