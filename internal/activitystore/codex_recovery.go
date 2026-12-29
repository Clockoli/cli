//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
)

const codexRecoveryMigration = `
 CREATE TABLE IF NOT EXISTS codex_source_aliases(path_id TEXT PRIMARY KEY, source_id TEXT NOT NULL REFERENCES sources(source_id) ON DELETE CASCADE);
 CREATE TABLE IF NOT EXISTS codex_source_rebindings(
   source_id TEXT NOT NULL REFERENCES sources(source_id) ON DELETE CASCADE, generation INTEGER NOT NULL,
   offset INTEGER NOT NULL, fingerprint TEXT NOT NULL, prior_identity TEXT NOT NULL, current_identity TEXT NOT NULL,
   PRIMARY KEY(source_id,generation,offset,fingerprint,prior_identity,current_identity));
 PRAGMA user_version=36;`

const jsonlRebindingMigration = `
 DROP TRIGGER IF EXISTS reconciliation_source_changed;
 CREATE TRIGGER reconciliation_source_changed AFTER UPDATE OF generation,offset,fingerprint,status,source_size,source_identity ON sources
 WHEN new.status='complete' AND (old.generation!=new.generation OR old.offset!=new.offset OR old.fingerprint!=new.fingerprint OR old.source_size!=new.source_size OR old.source_identity!=new.source_identity)
 BEGIN
   DELETE FROM reconciliation_decisions WHERE source_id=old.source_id AND NOT (
    new.harness IN ('codex','claude') AND new.type='jsonl' AND new.source_identity=source_identity
    AND new.generation=source_generation AND new.offset=new.source_size AND (
     (new.offset>source_size AND EXISTS(SELECT 1 FROM codex_append_proofs a WHERE a.decision_id=reconciliation_decisions.id
       AND a.fingerprint=new.fingerprint AND a.size=new.offset))
     OR (old.source_identity!=new.source_identity
       AND old.generation=new.generation AND old.offset=new.offset AND old.fingerprint=new.fingerprint
       AND source_offset=new.offset AND source_size=new.source_size AND source_fingerprint=new.fingerprint
       AND EXISTS(SELECT 1 FROM codex_source_rebindings r WHERE r.source_id=old.source_id AND r.generation=new.generation
         AND r.offset=new.offset AND r.fingerprint=new.fingerprint AND r.prior_identity=old.source_identity
         AND r.current_identity=new.source_identity))));
 END;
 PRAGMA user_version=37;`

// CodexSessionSources locates possible copies by their keyed native session.
// A match here is only a search hint; the caller still verifies the full prefix.
func (s *Store) CodexSessionSources(ctx context.Context, nativeSession string) ([]StoredSource, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.source_id,s.generation,s.offset,s.fingerprint,s.status,s.source_size,s.source_identity
 FROM source_sessions ss JOIN sources s ON s.source_id=ss.source_id
 WHERE ss.session_id=? AND s.harness='codex' AND s.type='jsonl' AND s.offset>0 AND s.offset=s.source_size`,
		s.ScopedID("session", "codex", nativeSession))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []StoredSource
	for rows.Next() {
		v := StoredSource{Harness: "codex", Type: "jsonl"}
		if err := rows.Scan(&v.ID, &v.Cursor.Generation, &v.Cursor.Offset, &v.Cursor.Fingerprint, &v.Cursor.Status, &v.Cursor.SourceSize, &v.Cursor.SourceIdentity); err != nil {
			return nil, err
		}
		found = append(found, v)
	}
	return found, rows.Err()
}

// RebindVerifiedCodex requires verification of the exact existing prefix at
// the supplied physical identity. Empty pathID means the known path. An
// alternate path can be registered without changing the bound identity when
// the original is present. No evidence is copied or projected.
func (s *Store) RebindVerifiedCodex(ctx context.Context, sourceID, pathID string, prior CursorState, identity string, bind bool) error {
	return s.rebindVerifiedJSONL(ctx, "codex", sourceID, pathID, prior, identity, bind)
}

// RebindVerifiedClaude restores a known path only after the collector has
// authenticated the existing prefix against the replacement's identity.
func (s *Store) RebindVerifiedClaude(ctx context.Context, sourceID string, prior CursorState, identity string) error {
	return s.rebindVerifiedJSONL(ctx, "claude", sourceID, "", prior, identity, true)
}

func (s *Store) rebindVerifiedJSONL(ctx context.Context, harness, sourceID, pathID string, prior CursorState, identity string, bind bool) error {
	if !digest(sourceID) || pathID != "" && !digest(pathID) || !digest(identity) || !digest(prior.SourceIdentity) ||
		prior.Generation < 1 || prior.Offset <= 0 || prior.Offset != prior.SourceSize || !digest(prior.Fingerprint) ||
		!oneOf(prior.Status, "complete", "partial", "missing") {
		return ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var live CursorState
	if err = tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources
 WHERE source_id=? AND harness=? AND type='jsonl'`, sourceID, harness).Scan(&live.Generation, &live.Offset,
		&live.Fingerprint, &live.Status, &live.SourceSize, &live.SourceIdentity); err != nil || live != prior {
		return ErrConflict
	}
	if _, staged, err := stageIn(ctx, tx, sourceID); err != nil || staged {
		return ErrConflict
	}
	if pathID != "" && pathID != sourceID {
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT source_id FROM sources WHERE source_id=?
 UNION ALL SELECT source_id FROM codex_source_aliases WHERE path_id=?`, pathID, pathID).Scan(&existing)
		if err == nil && existing != sourceID || err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO codex_source_aliases(path_id,source_id) VALUES(?,?)`, pathID, sourceID); err != nil {
			return err
		}
	}
	if !bind {
		return tx.Commit()
	}
	if prior.SourceIdentity != identity {
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO codex_source_rebindings
 VALUES(?,?,?,?,?,?)`, sourceID, prior.Generation, prior.Offset, prior.Fingerprint, prior.SourceIdentity, identity); err != nil {
			return err
		}
		// Move only source bindings which were valid on the authenticated
		// prefix. The existing trigger removes other stale decision rows.
		_, err = tx.ExecContext(ctx, `UPDATE reconciliation_decisions SET source_identity=?1 WHERE id IN (
 SELECT d.id FROM reconciliation_decisions d JOIN sources s ON s.source_id=d.source_id
 AND s.generation=d.source_generation AND s.source_identity=d.source_identity `+verifiedWorkCursor+`
 WHERE d.source_id=?2 AND d.source_status='complete')`, identity, sourceID)
		if err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE sources SET source_identity=?,status='complete' WHERE source_id=?`, identity, sourceID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO scan_outcomes(source_id,generation,status,error_count,error_code) VALUES(?,?,'complete',0,'')
 ON CONFLICT(source_id) DO UPDATE SET status=excluded.status,error_count=0,error_code=''`, sourceID, prior.Generation); err != nil {
		return err
	}
	return tx.Commit()
}
