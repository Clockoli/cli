//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
)

// VerifiedSourceVersion records a keyed, content-free physical file version
// for a published cursor. A blocked replacement uses a disjoint key. The caller must use a
// platform change counter that advances on an in-place rewrite, not mtime alone.
// A lost or stale marker only makes the next collection slower.
func (s *Store) VerifiedSourceVersion(ctx context.Context, sourceID string, cursor CursorState, version string) (bool, error) {
	if !digest(sourceID) || !digest(version) || (cursor.Status != "complete" && cursor.Status != "partial") || cursor.Offset != cursor.SourceSize {
		return false, errors.New("activitystore: invalid verified source version")
	}
	key := s.ScopedID("verified-jsonl-source-v1", sourceID)
	if cursor.Status == "partial" {
		key = s.ScopedID("blocked-window-replacement-v1", sourceID, cursor.SourceIdentity, cursor.Fingerprint)
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, errors.New("activitystore: verified source begin failed")
	}
	defer tx.Rollback()
	var current CursorState
	var marker string
	err = tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, sourceID).Scan(&current.Generation, &current.Offset, &current.Fingerprint, &current.Status, &current.SourceSize, &current.SourceIdentity)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errors.New("activitystore: verified source read failed")
	}
	if current != cursor {
		return false, nil
	}
	err = tx.QueryRowContext(ctx, `SELECT evidence_id FROM reconciliation_cursors WHERE scope_id=? AND scope_revision=0 AND timestamp_ms=0`, key).Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errors.New("activitystore: verified source marker read failed")
	}
	if err := tx.Commit(); err != nil {
		return false, errors.New("activitystore: verified source commit failed")
	}
	return marker == version, nil
}

// RecordVerifiedSourceVersion checks the committed source cursor under the
// same write lock as its marker. Crashes between source publication and here
// fail closed; a later cursor mutation cannot make this marker match again.
func (s *Store) RecordVerifiedSourceVersion(ctx context.Context, sourceID string, cursor CursorState, version string) error {
	if !digest(sourceID) || !digest(version) || (cursor.Status != "complete" && cursor.Status != "partial") || cursor.Offset != cursor.SourceSize || !digest(cursor.Fingerprint) {
		return errors.New("activitystore: invalid verified source version")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: verified source begin failed")
	}
	defer tx.Rollback()
	var current CursorState
	err = tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, sourceID).Scan(&current.Generation, &current.Offset, &current.Fingerprint, &current.Status, &current.SourceSize, &current.SourceIdentity)
	if errors.Is(err, sql.ErrNoRows) || err == nil && current != cursor {
		return ErrConflict
	}
	if err != nil {
		return errors.New("activitystore: verified source read failed")
	}
	key := s.ScopedID("verified-jsonl-source-v1", sourceID)
	if cursor.Status == "partial" {
		key = s.ScopedID("blocked-window-replacement-v1", sourceID, cursor.SourceIdentity, cursor.Fingerprint)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO reconciliation_cursors(scope_id,scope_revision,timestamp_ms,evidence_id) VALUES(?,0,0,?) ON CONFLICT(scope_id) DO UPDATE SET scope_revision=0,timestamp_ms=0,evidence_id=excluded.evidence_id`, key, version); err != nil {
		return errors.New("activitystore: verified source marker write failed")
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: verified source marker commit failed")
	}
	return nil
}

// EnrichClaudeOutput fills only absent breakdowns of the exact final
// snapshots already collected in scope. Never insert/rebind usage or
// change a cursor, publication, execution interval or total.
func (s *Store) EnrichClaudeOutput(ctx context.Context, id string, expected CursorState, events []UsageEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var c CursorState
	err = tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=? AND harness='claude' AND type='jsonl'`, id).Scan(&c.Generation, &c.Offset, &c.Fingerprint, &c.Status, &c.SourceSize, &c.SourceIdentity)
	if err != nil || c != expected || c.Status != "complete" || c.Offset != c.SourceSize {
		return ErrConflict
	}
	for _, u := range events {
		if u.OutputTokens == nil || u.ReasoningTokens == nil || *u.ReasoningTokens < 0 || *u.ReasoningTokens > *u.OutputTokens {
			return ErrConflict
		}
		if _, err = tx.ExecContext(ctx, `UPDATE usage_events SET reasoning_tokens=? WHERE source_id=? AND id=? AND session_id=? AND scope_kind='message' AND ordinal=? AND timestamp_ms=? AND output_tokens=? AND reasoning_tokens IS NULL`, *u.ReasoningTokens, id, u.ID, u.SessionID, u.Ordinal, u.TimestampMS, *u.OutputTokens); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO reconciliation_cursors(scope_id,scope_revision,timestamp_ms,evidence_id) VALUES(?,0,0,?)`, s.ScopedID("claude-output-lineage-v2", id), c.Fingerprint); err != nil {
		return err
	}
	return tx.Commit()
}
