//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// HermesPhysicalMarker returns only a marker bound to the exact published
// complete cursor in this store. A restored older store cannot reuse a newer
// filesystem marker. The marker itself contains only a keyed physical stamp.
func (s *Store) HermesPhysicalMarker(ctx context.Context, sourceID string, expected CursorState) (string, bool, error) {
	if !digest(sourceID) {
		return "", false, ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	var actual CursorState
	err = tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, sourceID).Scan(&actual.Generation, &actual.Offset, &actual.Fingerprint, &actual.Status, &actual.SourceSize, &actual.SourceIdentity)
	if errors.Is(err, sql.ErrNoRows) || actual != expected || actual.Status != "complete" || actual.Generation < 1 || actual.Offset != actual.SourceSize {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var stamp string
	err = tx.QueryRowContext(ctx, `SELECT physical_stamp FROM hermes_physical_markers WHERE source_id=? AND generation=? AND fingerprint=? AND source_size=? AND source_identity=?`, sourceID, actual.Generation, actual.Fingerprint, actual.SourceSize, actual.SourceIdentity).Scan(&stamp)
	if errors.Is(err, sql.ErrNoRows) || err != nil && strings.Contains(err.Error(), "no such table") {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if err = tx.Commit(); err != nil {
		return "", false, err
	}
	return stamp, digest(stamp), nil
}

// RecordHermesPhysicalMarker CASes a complete published cursor in the current
// store before recording the keyed stamp. It is called only after verified EOF.
func (s *Store) RecordHermesPhysicalMarker(ctx context.Context, sourceID string, cursor CursorState, stamp string) error {
	if !digest(sourceID) || !digest(stamp) || cursor.Status != "complete" || cursor.Generation < 1 || cursor.Offset != cursor.SourceSize {
		return ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var actual CursorState
	err = tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, sourceID).Scan(&actual.Generation, &actual.Offset, &actual.Fingerprint, &actual.Status, &actual.SourceSize, &actual.SourceIdentity)
	if errors.Is(err, sql.ErrNoRows) || actual != cursor {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS hermes_physical_markers(source_id TEXT PRIMARY KEY REFERENCES sources(source_id) ON DELETE CASCADE,generation INTEGER NOT NULL,fingerprint TEXT NOT NULL,source_size INTEGER NOT NULL,source_identity TEXT NOT NULL,physical_stamp TEXT NOT NULL)`)
	if err != nil {
		return err
	}
	// Every supported live Apply and staged promotion updates the source row;
	// invalidate even if its cursor values are unchanged. The trigger is O(1)
	// per source write, not per observation in a large replacement.
	_, err = tx.ExecContext(ctx, `CREATE TRIGGER IF NOT EXISTS hermes_marker_source_update AFTER UPDATE ON sources BEGIN DELETE FROM hermes_physical_markers WHERE source_id=NEW.source_id; END`)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO hermes_physical_markers VALUES(?,?,?,?,?,?) ON CONFLICT(source_id) DO UPDATE SET generation=excluded.generation,fingerprint=excluded.fingerprint,source_size=excluded.source_size,source_identity=excluded.source_identity,physical_stamp=excluded.physical_stamp`, sourceID, cursor.Generation, cursor.Fingerprint, cursor.SourceSize, cursor.SourceIdentity, stamp)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ConfirmHermesPhysicalMarker rechecks marker and source in the same write
// transaction, drops any interrupted stage and restores a complete outcome.
func (s *Store) ConfirmHermesPhysicalMarker(ctx context.Context, sourceID string, cursor CursorState, stamp string) error {
	if !digest(sourceID) || !digest(stamp) || cursor.Generation < 1 || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize {
		return ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var actual CursorState
	err = tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, sourceID).Scan(&actual.Generation, &actual.Offset, &actual.Fingerprint, &actual.Status, &actual.SourceSize, &actual.SourceIdentity)
	if errors.Is(err, sql.ErrNoRows) || actual != cursor {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	var saved string
	err = tx.QueryRowContext(ctx, `SELECT physical_stamp FROM hermes_physical_markers WHERE source_id=? AND generation=? AND fingerprint=? AND source_size=? AND source_identity=?`, sourceID, cursor.Generation, cursor.Fingerprint, cursor.SourceSize, cursor.SourceIdentity).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) || saved != stamp {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM replacement_stages WHERE source_id=?`, sourceID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO scan_outcomes(source_id,generation,status,error_count,error_code) VALUES(?,?,'complete',0,'') ON CONFLICT(source_id) DO UPDATE SET generation=excluded.generation,status=excluded.status,error_count=0,error_code=''`, sourceID, cursor.Generation); err != nil {
		return err
	}
	return tx.Commit()
}
