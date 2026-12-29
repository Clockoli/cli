//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
)

// StagedReplacement is private reconciliation state, not a published source.
// The cursor describes the replacement scan, while Base remains the exact
// published cursor against which every stage write and promotion is checked.
type StagedReplacement struct {
	SourceID string      `json:"-"`
	Base     CursorState `json:"-"`
	Cursor   CursorState `json:"-"`
	Revision int64       `json:"-"`
	Outcome  ScanOutcome `json:"-"`
	EOF      bool        `json:"-"`
}

// StageBatch carries only already-normalized, HMAC-identified evidence.
// RestartStage requires Base and optionally Expected to discard an old stage;
// AdvanceStage requires Expected and never changes the published source.
type StageBatch struct {
	Base     CursorState
	Expected *StagedReplacement
	Batch    Batch
	EOF      bool // True only when the replacement reader reached the actual EOF.
}

func stageIn(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (StagedReplacement, bool, error) {
	var st StagedReplacement
	st.SourceID = id
	var eof int
	err := q.QueryRowContext(ctx, `SELECT base_generation,base_offset,base_fingerprint,base_status,base_source_size,base_source_identity,generation,offset,fingerprint,status,source_size,source_identity,revision,outcome_status,error_count,error_code,eof FROM replacement_stages WHERE source_id=?`, id).Scan(&st.Base.Generation, &st.Base.Offset, &st.Base.Fingerprint, &st.Base.Status, &st.Base.SourceSize, &st.Base.SourceIdentity, &st.Cursor.Generation, &st.Cursor.Offset, &st.Cursor.Fingerprint, &st.Cursor.Status, &st.Cursor.SourceSize, &st.Cursor.SourceIdentity, &st.Revision, &st.Outcome.Status, &st.Outcome.ErrorCount, &st.Outcome.ErrorCode, &eof)
	if errors.Is(err, sql.ErrNoRows) {
		return StagedReplacement{}, false, nil
	}
	if err != nil {
		return StagedReplacement{}, false, errors.New("activitystore: stage read failed")
	}
	st.EOF = eof == 1
	if eof < 0 || eof > 1 || !digest(st.Base.Fingerprint) || !digest(st.Cursor.Fingerprint) || !validStatus(st.Base.Status) || !validStatus(st.Cursor.Status) || !validStatus(st.Outcome.Status) || st.Revision < 1 || st.Cursor.Generation != st.Base.Generation+1 || !validStageSize(st.Base) || !validStageSize(st.Cursor) || (st.EOF && st.Cursor.Offset != st.Cursor.SourceSize) || st.Outcome.ErrorCount < 0 || !oneOf(st.Outcome.ErrorCode, "", "parse", "io", "permission", "invalid_data", "unknown") {
		return StagedReplacement{}, false, errors.New("activitystore: invalid stage metadata")
	}
	return st, true, nil
}
func (s *Store) Stage(ctx context.Context, id string) (StagedReplacement, bool, error) {
	if !digest(id) {
		return StagedReplacement{}, false, errors.New("activitystore: invalid source ID")
	}
	return stageIn(ctx, s.db, id)
}
func stageCAS(ctx context.Context, tx *sql.Tx, st StagedReplacement) error {
	if !digest(st.SourceID) {
		return ErrConflict
	}
	var live CursorState
	err := tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, st.SourceID).Scan(&live.Generation, &live.Offset, &live.Fingerprint, &live.Status, &live.SourceSize, &live.SourceIdentity)
	if errors.Is(err, sql.ErrNoRows) || live != st.Base {
		return ErrConflict
	}
	if err != nil {
		return errors.New("activitystore: live cursor read failed")
	}
	current, ok, err := stageIn(ctx, tx, st.SourceID)
	if err != nil {
		return err
	}
	if !ok || current != st {
		return ErrConflict
	}
	return nil
}
func baseCAS(ctx context.Context, tx *sql.Tx, b StageBatch) error {
	var live CursorState
	var harness, typ string
	err := tx.QueryRowContext(ctx, `SELECT harness,type,generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, b.Batch.Source.ID).Scan(&harness, &typ, &live.Generation, &live.Offset, &live.Fingerprint, &live.Status, &live.SourceSize, &live.SourceIdentity)
	if errors.Is(err, sql.ErrNoRows) || live != b.Base || harness != b.Batch.Source.Harness || typ != b.Batch.Source.Type {
		return ErrConflict
	}
	if err != nil {
		return errors.New("activitystore: live cursor read failed")
	}
	return nil
}
func (s *Store) RestartStage(ctx context.Context, b StageBatch) error {
	return s.writeStage(ctx, b, true)
}
func (s *Store) AdvanceStage(ctx context.Context, b StageBatch) error {
	return s.writeStage(ctx, b, false)
}

func validStageSize(c CursorState) bool {
	return c.Offset >= 0 && c.SourceSize >= c.Offset
}

func (s *Store) writeStage(ctx context.Context, b StageBatch, restart bool) error {
	if b.Expected != nil && b.Base == (CursorState{}) {
		b.Base = b.Expected.Base
	}
	if err := validate(b.Batch); err != nil {
		return err
	}
	if b.Batch.Replace || b.Batch.Expected != nil || !oneOf(b.Batch.Source.Type, "jsonl", "json", "sqlite") || b.Base.Generation < 0 || !digest(b.Base.Fingerprint) || !validStatus(b.Base.Status) || !validStageSize(b.Base) || !validStageSize(b.Batch.Source.CursorState) || (b.Base.SourceIdentity != "" && !digest(b.Base.SourceIdentity)) || b.Batch.Source.Generation != b.Base.Generation+1 || (b.EOF && (b.Batch.Source.Status != "complete" || b.Batch.Outcome.Status != "complete" || b.Batch.Outcome.ErrorCount != 0 || b.Batch.Source.Offset != b.Batch.Source.SourceSize)) {
		return errors.New("activitystore: invalid stage cursor")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: stage begin failed")
	}
	defer tx.Rollback()
	if err = baseCAS(ctx, tx, b); err != nil {
		return err
	}
	current, exists, err := stageIn(ctx, tx, b.Batch.Source.ID)
	if err != nil {
		return err
	}
	if restart {
		if b.Expected == nil {
			if exists {
				return ErrConflict
			}
		} else if !exists || current != *b.Expected {
			return ErrConflict
		}
		if exists {
			if _, err = tx.ExecContext(ctx, `DELETE FROM replacement_stages WHERE source_id=?`, b.Batch.Source.ID); err != nil {
				return errors.New("activitystore: stage restart failed")
			}
		}
		if b.Batch.Source.Offset < 0 {
			return ErrConflict
		}
		revision, err := nextStageRevision(ctx, tx, b.Batch.Source.ID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO replacement_stages VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, b.Batch.Source.ID, b.Base.Generation, b.Base.Offset, b.Base.Fingerprint, b.Base.Status, b.Base.SourceSize, b.Base.SourceIdentity, b.Batch.Source.Generation, revision, b.Batch.Source.Offset, b.Batch.Source.Fingerprint, b.Batch.Source.Status, b.Batch.Source.SourceSize, b.Batch.Source.SourceIdentity, b.Batch.Outcome.Status, b.Batch.Outcome.ErrorCount, b.Batch.Outcome.ErrorCode, b.EOF)
	} else {
		if b.Expected == nil || !exists || current != *b.Expected || current.Base != b.Base || current.Cursor.Generation != b.Batch.Source.Generation || current.Cursor.SourceIdentity != b.Batch.Source.SourceIdentity || current.Cursor.Offset > b.Batch.Source.Offset || current.Cursor.Status == "complete" {
			return ErrConflict
		}
		revision, err := nextStageRevision(ctx, tx, b.Batch.Source.ID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE replacement_stages SET revision=?,offset=?,fingerprint=?,status=?,source_size=?,outcome_status=?,error_count=?,error_code=?,eof=? WHERE source_id=?`, revision, b.Batch.Source.Offset, b.Batch.Source.Fingerprint, b.Batch.Source.Status, b.Batch.Source.SourceSize, b.Batch.Outcome.Status, b.Batch.Outcome.ErrorCount, b.Batch.Outcome.ErrorCode, b.EOF, b.Batch.Source.ID)
	}
	if err != nil {
		return errors.New("activitystore: stage cursor write failed")
	}
	id := b.Batch.Source.ID
	// Placeholder parents allow evidence to arrive across bounded batches. They
	// cannot escape into live tables until a complete promotion transaction.
	for _, v := range b.Batch.Sessions {
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO stage_sessions(source_id,id) VALUES(?,?)`, id, v.ID); err != nil {
			return errors.New("activitystore: stage session failed")
		}
	}
	for _, v := range b.Batch.Turns {
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO stage_sessions(source_id,id) VALUES(?,?)`, id, v.SessionID); err != nil {
			return errors.New("activitystore: stage session failed")
		}
		if err = stageParentTurn(ctx, tx, id, v.ID, v.SessionID); err != nil {
			return err
		}
	}
	for _, v := range b.Batch.Observations {
		if hermesCopiedMessage(b.Batch.Source, v) {
			// Insert first; an ignored copy must not add an orphan parent.
			continue
		}
		if err = stageReference(ctx, tx, id, v.SessionID, v.TurnID); err != nil {
			return err
		}
	}
	for _, v := range b.Batch.Usage {
		if err = stageReference(ctx, tx, id, v.SessionID, v.TurnID); err != nil {
			return err
		}
	}
	for _, v := range b.Batch.Sessions {
		if err = stageClaim(ctx, tx, "stage_sessions", id, v.ID, v.StartedMS, v.EndedMS, v.Status); err != nil {
			return err
		}
	}
	for _, v := range b.Batch.Turns {
		if err = stageClaim(ctx, tx, "stage_turns", id, v.ID, v.StartedMS, v.EndedMS, v.Status); err != nil {
			return err
		}
	}
	// One page can contain hundreds of messages from the same session. Keep
	// copied-message parent writes bounded by distinct inserted parents, while
	// retaining the insert-first rule for cross-session UID copies.
	hermesParents := make(map[string]struct{})
	for _, v := range b.Batch.Observations {
		if v.RequestDigest != "" && (!digest(v.RequestDigest) || v.Role != "user") {
			return ErrConflict
		}
		if hermesCopiedMessage(b.Batch.Source, v) {
			r, writeErr := tx.ExecContext(ctx, `INSERT INTO stage_observations(source_id,id,session_id,turn_id,kind,role,timestamp_ms,request_digest) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(source_id,id) DO NOTHING`, id, v.ID, v.SessionID, nil, v.Kind, v.Role, v.TimestampMS, nullID(v.RequestDigest))
			if writeErr != nil {
				return errors.New("activitystore: stage observation failed")
			}
			n, writeErr := r.RowsAffected()
			if writeErr != nil {
				return errors.New("activitystore: stage observation count failed")
			}
			if n == 1 {
				if _, seen := hermesParents[v.SessionID]; !seen {
					if err = stageReference(ctx, tx, id, v.SessionID, ""); err != nil {
						return err
					}
					hermesParents[v.SessionID] = struct{}{}
				}
				continue
			}
			// The unique (source_id,id) index handles the common case; read
			// existing evidence only when an ID collides across pages.
			var kind, role string
			var stamp int64
			var turn sql.NullString
			if err = tx.QueryRowContext(ctx, `SELECT kind,role,timestamp_ms,turn_id FROM stage_observations WHERE source_id=? AND id=?`, id, v.ID).Scan(&kind, &role, &stamp, &turn); err != nil || kind != v.Kind || role != v.Role || stamp != v.TimestampMS || turn.Valid {
				return ErrConflict
			}
			continue
		}
		r, writeErr := tx.ExecContext(ctx, `INSERT INTO stage_observations(source_id,id,session_id,turn_id,kind,role,timestamp_ms,request_digest,node_id,completed_ms,primary_model) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(source_id,id) DO UPDATE SET primary_model=excluded.primary_model,node_id=excluded.node_id,completed_ms=excluded.completed_ms,request_digest=excluded.request_digest,kind=excluded.kind,role=excluded.role,timestamp_ms=excluded.timestamp_ms WHERE stage_observations.session_id=excluded.session_id AND stage_observations.turn_id IS excluded.turn_id`, id, v.ID, v.SessionID, nullID(v.TurnID), v.Kind, v.Role, v.TimestampMS, nullID(v.RequestDigest), nullID(v.NodeID), nullableUsageTimestamp(v.CompletedMS), nullID(modelName(v.PrimaryModel)))
		if writeErr != nil {
			return errors.New("activitystore: stage observation failed")
		}
		if n, writeErr := r.RowsAffected(); writeErr != nil || n != 1 {
			return ErrConflict
		}
	}
	for _, v := range b.Batch.Usage {
		r, writeErr := tx.ExecContext(ctx, `INSERT INTO stage_usage VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(source_id,id) DO UPDATE SET timestamp_ms=excluded.timestamp_ms,semantics=excluded.semantics,scope_id=excluded.scope_id,scope_kind=excluded.scope_kind,ordinal=excluded.ordinal,input_tokens=excluded.input_tokens,cached_tokens=excluded.cached_tokens,cache_write_tokens=excluded.cache_write_tokens,output_tokens=excluded.output_tokens,reasoning_tokens=excluded.reasoning_tokens,model=excluded.model,native_total=excluded.native_total WHERE stage_usage.session_id=excluded.session_id AND stage_usage.turn_id IS excluded.turn_id`, id, v.ID, v.SessionID, nullID(v.TurnID), nullableUsageTimestamp(v.TimestampMS), v.Semantics, v.ScopeID, v.ScopeKind, v.Ordinal, v.InputTokens, v.CachedTokens, v.CacheWriteTokens, v.OutputTokens, v.ReasoningTokens, modelName(v.Model), v.NativeTotal)
		if writeErr != nil {
			return errors.New("activitystore: stage usage failed")
		}
		if n, writeErr := r.RowsAffected(); writeErr != nil || n != 1 {
			return ErrConflict
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: stage commit failed")
	}
	return nil
}

// Hermes message IDs are keyed by source and normalized native UID (or by
// session and row ID when no UID exists). Only Hermes SQLite messages may
// preserve the first parent of a copied message ID.
func hermesCopiedMessage(source Source, observation Observation) bool {
	return source.Harness == "hermes" && source.Type == "sqlite" && observation.Kind == "message" && observation.TurnID == ""
}

// Keep revisions beyond discards so an old, otherwise identical stage handle
// cannot authenticate a newly started replacement of the same live cursor.
func nextStageRevision(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	var previous int64
	err := tx.QueryRowContext(ctx, `SELECT revision FROM stage_revisions WHERE source_id=?`, id).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, errors.New("activitystore: stage revision unavailable")
	}
	if previous == int64(^uint64(0)>>1) {
		return 0, ErrConflict
	}
	var revision int64
	err = tx.QueryRowContext(ctx, `INSERT INTO stage_revisions(source_id,revision) VALUES(?,1) ON CONFLICT(source_id) DO UPDATE SET revision=revision+1 RETURNING revision`, id).Scan(&revision)
	if err != nil || revision <= previous {
		return 0, errors.New("activitystore: stage revision failed")
	}
	return revision, nil
}

func stageParentTurn(ctx context.Context, tx *sql.Tx, id, turn, session string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO stage_turns(source_id,id,session_id) VALUES(?,?,?) ON CONFLICT(source_id,id) DO UPDATE SET session_id=excluded.session_id WHERE stage_turns.session_id=excluded.session_id`, id, turn, session); err != nil {
		return errors.New("activitystore: stage turn failed")
	}
	var known string
	if err := tx.QueryRowContext(ctx, `SELECT session_id FROM stage_turns WHERE source_id=? AND id=?`, id, turn).Scan(&known); err != nil || known != session {
		return ErrConflict
	}
	return nil
}
func stageReference(ctx context.Context, tx *sql.Tx, id, session, turn string) error {
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO stage_sessions(source_id,id) VALUES(?,?)`, id, session); err != nil {
		return errors.New("activitystore: stage parent failed")
	}
	if turn != "" {
		return stageParentTurn(ctx, tx, id, turn, session)
	}
	return nil
}
func stageClaim(ctx context.Context, tx *sql.Tx, table, id, claim string, start, end *int64, status string) error {
	// table is a hardcoded caller constant, never supplied from an external ID.
	_, err := tx.ExecContext(ctx, `UPDATE `+table+` SET status=CASE WHEN status='conflicting' OR ?='conflicting' OR (started_ms IS NOT NULL AND ? IS NOT NULL AND started_ms!=?) OR (ended_ms IS NOT NULL AND ? IS NOT NULL AND ended_ms!=?) OR (status IN ('completed','aborted') AND ? IN ('completed','aborted') AND status!=?) THEN 'conflicting' WHEN ? IN ('completed','aborted') THEN ? WHEN status IN ('completed','aborted') THEN status WHEN status IS NULL OR status='unknown' THEN ? WHEN ?='active' THEN 'active' ELSE status END,started_ms=coalesce(started_ms,?),ended_ms=coalesce(ended_ms,?) WHERE source_id=? AND id=?`, lifecycle(status), start, start, end, end, lifecycle(status), lifecycle(status), lifecycle(status), lifecycle(status), lifecycle(status), lifecycle(status), start, end, id, claim)
	if err != nil {
		return errors.New("activitystore: stage claim failed")
	}
	return nil
}

// DiscardStage invalidates only the exact stage revision. A stale live base
// does not prevent cleanup of a stage that can no longer be promoted.
func (s *Store) DiscardStage(ctx context.Context, st StagedReplacement) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: stage begin failed")
	}
	defer tx.Rollback()
	current, ok, err := stageIn(ctx, tx, st.SourceID)
	if err != nil {
		return err
	}
	if !ok || current != st {
		return ErrConflict
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM replacement_stages WHERE source_id=?`, st.SourceID); err != nil {
		return errors.New("activitystore: stage discard failed")
	}
	return tx.Commit()
}

// ConfirmUnchangedStage completes a verified full snapshot without replacing
// published evidence. The stage revision and live base are checked in the same
// transaction as status restoration and private-stage deletion.
func (s *Store) ConfirmUnchangedStage(ctx context.Context, st StagedReplacement) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: confirmation begin failed")
	}
	defer tx.Rollback()
	if err = stageCAS(ctx, tx, st); err != nil {
		return err
	}
	old, candidate := st.Base, st.Cursor
	if old.Generation < 1 || !validStageSize(old) || old.Offset != old.SourceSize || !digest(old.Fingerprint) || !digest(old.SourceIdentity) || !oneOf(old.Status, "complete", "partial", "missing") ||
		!st.EOF || !validStageSize(candidate) || candidate.Offset != candidate.SourceSize || candidate.Generation != old.Generation+1 || candidate.Status != "complete" || st.Outcome.Status != "complete" || st.Outcome.ErrorCount != 0 || st.Outcome.ErrorCode != "" ||
		candidate.Fingerprint != old.Fingerprint || candidate.SourceIdentity != old.SourceIdentity || candidate.SourceSize != old.SourceSize {
		return ErrConflict
	}
	if _, err = tx.ExecContext(ctx, `UPDATE sources SET status='complete' WHERE source_id=?`, st.SourceID); err != nil {
		return errors.New("activitystore: confirmation source failed")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO scan_outcomes(source_id,generation,status,error_count,error_code) VALUES(?,?,'complete',0,'') ON CONFLICT(source_id) DO UPDATE SET generation=excluded.generation,status=excluded.status,error_count=excluded.error_count,error_code=excluded.error_code`, st.SourceID, old.Generation); err != nil {
		return errors.New("activitystore: confirmation outcome failed")
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM replacement_stages WHERE source_id=?`, st.SourceID); err != nil {
		return errors.New("activitystore: confirmation cleanup failed")
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: confirmation commit failed")
	}
	return nil
}

// StageCounts reads bounded aggregate counts for the exact stage revision and
// published base. A later successful PromoteStage CAS attests to this same set;
// callers must not report these counts unless promotion succeeds.
func (s *Store) StageCounts(ctx context.Context, st StagedReplacement) (int, int, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, 0, errors.New("activitystore: stage count begin failed")
	}
	defer tx.Rollback()
	if err = stageCAS(ctx, tx, st); err != nil {
		return 0, 0, err
	}
	var observations, usage int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM stage_observations WHERE source_id=?`, st.SourceID).Scan(&observations); err != nil {
		return 0, 0, errors.New("activitystore: stage observation count failed")
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM stage_usage WHERE source_id=?`, st.SourceID).Scan(&usage); err != nil {
		return 0, 0, errors.New("activitystore: stage usage count failed")
	}
	if err = tx.Commit(); err != nil {
		return 0, 0, errors.New("activitystore: stage count commit failed")
	}
	return observations, usage, nil
}

// PreserveHermesDateHistory adds previously published out-of-window evidence
// to a complete private date stage. It never copies transcript data. The cap
// deliberately refuses large histories rather than making a bounded source
// read into an unbounded store replacement.
func (s *Store) PreserveHermesDateHistory(ctx context.Context, st StagedReplacement, startMS, endMS int64) (StagedReplacement, error) {
	if startMS < 0 || startMS >= endMS || !st.EOF || st.Cursor.Status != "complete" {
		return StagedReplacement{}, ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StagedReplacement{}, err
	}
	defer tx.Rollback()
	if err = stageCAS(ctx, tx, st); err != nil {
		return StagedReplacement{}, err
	}
	var observations, sessions, usage int
	for _, v := range []struct {
		query string
		count *int
	}{
		{`SELECT count(*) FROM observations WHERE source_id=?`, &observations},
		{`SELECT count(*) FROM source_sessions WHERE source_id=?`, &sessions},
		{`SELECT count(*) FROM usage_events WHERE source_id=?`, &usage},
	} {
		if err = tx.QueryRowContext(ctx, v.query, st.SourceID).Scan(v.count); err != nil {
			return StagedReplacement{}, errors.New("activitystore: history count failed")
		}
	}
	if observations > 8192 || sessions > 4096 || usage > 4096 {
		return StagedReplacement{}, ErrHistoryBudget
	}
	id := st.SourceID
	for i, q := range []string{
		`INSERT OR IGNORE INTO stage_sessions(source_id,id,started_ms,ended_ms,status) SELECT source_id,session_id,started_ms,ended_ms,status FROM source_sessions WHERE source_id=?`,
		`INSERT OR IGNORE INTO stage_turns(source_id,id,session_id,started_ms,ended_ms,status) SELECT st.source_id,st.turn_id,t.session_id,st.started_ms,st.ended_ms,st.status FROM source_turns st JOIN turns t ON t.id=st.turn_id WHERE st.source_id=?`,
		`INSERT OR IGNORE INTO stage_observations(source_id,id,session_id,turn_id,kind,role,timestamp_ms,request_digest,node_id,completed_ms) SELECT source_id,id,session_id,turn_id,kind,role,timestamp_ms,request_digest,node_id,completed_ms FROM observations WHERE source_id=? AND (timestamp_ms<? OR timestamp_ms>=?)`,
		`INSERT OR IGNORE INTO stage_usage(source_id,id,session_id,turn_id,timestamp_ms,semantics,scope_id,scope_kind,ordinal,input_tokens,cached_tokens,cache_write_tokens,output_tokens,reasoning_tokens,model,native_total) SELECT source_id,id,session_id,turn_id,timestamp_ms,semantics,scope_id,scope_kind,ordinal,input_tokens,cached_tokens,cache_write_tokens,output_tokens,reasoning_tokens,model,native_total FROM usage_events WHERE source_id=? AND (timestamp_ms IS NULL OR timestamp_ms<? OR timestamp_ms>=?)`,
	} {
		args := []any{id}
		if i >= 2 {
			args = append(args, startMS, endMS)
		}
		if _, err = tx.ExecContext(ctx, q, args...); err != nil {
			return StagedReplacement{}, errors.New("activitystore: history preservation failed")
		}
	}
	revision, err := nextStageRevision(ctx, tx, id)
	if err != nil {
		return StagedReplacement{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE replacement_stages SET revision=? WHERE source_id=?`, revision, id); err != nil {
		return StagedReplacement{}, err
	}
	if err = tx.Commit(); err != nil {
		return StagedReplacement{}, err
	}
	st.Revision = revision
	return st, nil
}

// ErrHistoryBudget means a date replacement cannot preserve its old history
// within the invocation bound; no stage may be published in this case.
var ErrHistoryBudget = errors.New("activitystore: history budget exceeded")

// PromoteStage atomically publishes a complete staged generation. Only source
// IDs and small pages of affected parent IDs enter Go; evidence stays in SQL.
func (s *Store) PromoteStage(ctx context.Context, st StagedReplacement) error {
	return s.promoteStage(ctx, st, 0, 0)
}

// PromoteWindow applies authoritative changes only inside the observed interval.
// Keep unrelated history in place, including counters without an event time.
func (s *Store) PromoteWindow(ctx context.Context, st StagedReplacement, lo, hi int64) error {
	if lo < 0 || lo >= hi {
		return ErrConflict
	}
	return s.promoteStage(ctx, st, lo, hi)
}

func (s *Store) promoteStage(ctx context.Context, st StagedReplacement, lo, hi int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: promotion begin failed")
	}
	defer tx.Rollback()
	if err = stageCAS(ctx, tx, st); err != nil {
		return err
	}
	if !validStageSize(st.Base) || !validStageSize(st.Cursor) || !st.EOF || st.Cursor.Offset != st.Cursor.SourceSize || st.Cursor.Status != "complete" || st.Outcome.Status != "complete" || st.Outcome.ErrorCount != 0 {
		return errors.New("activitystore: incomplete stage")
	}
	id := st.SourceID
	if err = snapshotSourceObservations(ctx, tx, id); err != nil {
		return err
	}
	if err = sourceTimeSnapshot(ctx, tx, id, true, nil); err != nil {
		return errors.New("activitystore: promotion time snapshot failed")
	}
	if hi != 0 {
		if err = retainWindowDecisions(ctx, tx, id, lo, hi, st); err != nil {
			return err
		}
		// Remove superseded keyed rows as well as absent in-range rows. An
		// observation can move into the window without changing native identity.
		for _, q := range []string{
			`DELETE FROM observations WHERE source_id=?1 AND timestamp_ms>=?2 AND timestamp_ms<?3`,
			`DELETE FROM usage_events WHERE source_id=?1 AND timestamp_ms>=?2 AND timestamp_ms<?3`,
		} {
			if _, err = tx.ExecContext(ctx, q, id, lo, hi); err != nil {
				return errors.New("activitystore: window cleanup failed")
			}
		}
		for _, q := range []string{
			`DELETE FROM observations WHERE id IN (SELECT id FROM stage_observations WHERE source_id=?1) AND source_id=?1`,
			`DELETE FROM usage_events WHERE id IN (SELECT id FROM stage_usage WHERE source_id=?1) AND source_id=?1`,
			`DELETE FROM source_sessions WHERE source_id=?1 AND session_id IN (SELECT id FROM stage_sessions WHERE source_id=?1)`,
			`DELETE FROM source_turns WHERE source_id=?1 AND turn_id IN (SELECT id FROM stage_turns WHERE source_id=?1)`,
		} {
			if _, err = tx.ExecContext(ctx, q, id); err != nil {
				return errors.New("activitystore: window replacement failed")
			}
		}
	}
	queries := []string{
		`CREATE TEMP TABLE affected_sessions(id TEXT PRIMARY KEY)`, `CREATE TEMP TABLE affected_turns(id TEXT PRIMARY KEY)`,
		`INSERT OR IGNORE INTO affected_sessions SELECT id FROM stage_sessions WHERE source_id=?`,
		`INSERT OR IGNORE INTO affected_turns SELECT id FROM stage_turns WHERE source_id=?`,
	}
	if hi == 0 {
		queries = append(queries,
			`INSERT OR IGNORE INTO affected_sessions SELECT session_id FROM source_sessions WHERE source_id=?`,
			`INSERT OR IGNORE INTO affected_turns SELECT turn_id FROM source_turns WHERE source_id=?`,
			`DELETE FROM observations WHERE source_id=?`, `DELETE FROM usage_events WHERE source_id=?`,
			`DELETE FROM source_turns WHERE source_id=?`, `DELETE FROM source_sessions WHERE source_id=?`)
	}
	queries = append(queries,
		`INSERT OR IGNORE INTO sessions(id,started_ms,ended_ms,status) SELECT id,NULL,NULL,'unknown' FROM stage_sessions WHERE source_id=?`,
		`INSERT OR IGNORE INTO turns(id,session_id,started_ms,ended_ms,status) SELECT id,session_id,NULL,NULL,'unknown' FROM stage_turns WHERE source_id=?`,
		`INSERT INTO source_sessions(source_id,session_id,started_ms,ended_ms,status) SELECT source_id,id,started_ms,ended_ms,status FROM stage_sessions WHERE source_id=?`,
		`INSERT INTO source_turns(source_id,turn_id,started_ms,ended_ms,status) SELECT source_id,id,started_ms,ended_ms,status FROM stage_turns WHERE source_id=?`,
		`INSERT INTO observations(id,source_id,session_id,turn_id,kind,role,timestamp_ms,request_digest,node_id,completed_ms) SELECT id,source_id,session_id,turn_id,kind,role,timestamp_ms,request_digest,node_id,completed_ms FROM stage_observations WHERE source_id=?`,
		`INSERT INTO usage_events(id,source_id,session_id,turn_id,timestamp_ms,semantics,scope_id,scope_kind,ordinal,input_tokens,cached_tokens,cache_write_tokens,output_tokens,reasoning_tokens,model,native_total) SELECT id,source_id,session_id,turn_id,timestamp_ms,semantics,scope_id,scope_kind,ordinal,input_tokens,cached_tokens,cache_write_tokens,output_tokens,reasoning_tokens,model,native_total FROM stage_usage WHERE source_id=?`,
	)
	for _, q := range queries {
		if _, err = tx.ExecContext(ctx, q, id); err != nil {
			return errors.New("activitystore: promotion failed")
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO instruction_models(evidence_id,source_id,generation,model)
 SELECT id,source_id,?,primary_model FROM stage_observations WHERE source_id=? AND role='user' AND primary_model IS NOT NULL
 ON CONFLICT(evidence_id) DO UPDATE SET generation=excluded.generation,model=excluded.model`, st.Cursor.Generation, id); err != nil {
		return errors.New("activitystore: promotion model write failed")
	}

	if err = reconcileSourceObservations(ctx, tx, id, true); err != nil {
		return err
	}
	// INSERT OR IGNORE on a shared turn must not silently redirect its session.
	var mismatched int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM stage_turns st JOIN turns t ON t.id=st.id WHERE st.source_id=? AND st.session_id!=t.session_id`, id).Scan(&mismatched); err != nil || mismatched != 0 {
		return ErrConflict
	}
	if err = forAffected(ctx, tx, "affected_turns", func(v string) error { return materializeTurn(ctx, tx, v) }); err != nil {
		return err
	}
	if err = forAffected(ctx, tx, "affected_sessions", func(v string) error { return materializeSession(ctx, tx, v) }); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE sources SET generation=?,offset=?,fingerprint=?,status=?,source_size=?,source_identity=? WHERE source_id=?`, st.Cursor.Generation, st.Cursor.Offset, st.Cursor.Fingerprint, st.Cursor.Status, st.Cursor.SourceSize, st.Cursor.SourceIdentity, id); err != nil {
		return errors.New("activitystore: promotion cursor failed")
	}
	if hi != 0 {
		if err = restoreWindowDecisions(ctx, tx, id, lo, hi, st); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO scan_outcomes(source_id,generation,status,error_count,error_code) VALUES(?,?,?,?,?) ON CONFLICT(source_id) DO UPDATE SET generation=excluded.generation,status=excluded.status,error_count=excluded.error_count,error_code=excluded.error_code`, id, st.Cursor.Generation, st.Outcome.Status, st.Outcome.ErrorCount, st.Outcome.ErrorCode); err != nil {
		return errors.New("activitystore: promotion outcome failed")
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM replacement_stages WHERE source_id=?`, id); err != nil {
		return errors.New("activitystore: promotion cleanup failed")
	}
	for _, q := range []string{`DROP TABLE affected_turns`, `DROP TABLE affected_sessions`} {
		if _, err = tx.ExecContext(ctx, q); err != nil {
			return errors.New("activitystore: promotion cleanup failed")
		}
	}
	if err = reconcileSourceTime(ctx, tx, s, id, true, nil); err != nil {
		return errors.New("activitystore: promotion time reconciliation failed")
	}
	// Reconciliation needs old structured context and the new generation.
	// Drop obsolete evidence only after invalidation, before orphan cleanup.
	if _, err = tx.ExecContext(ctx, `DELETE FROM time_source_evidence WHERE source_id=?`, id); err != nil {
		return errors.New("activitystore: promotion time cleanup failed")
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE NOT EXISTS (SELECT 1 FROM source_sessions WHERE session_id=sessions.id)`); err != nil {
		return errors.New("activitystore: orphan cleanup failed")
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: promotion commit failed")
	}
	return nil
}
func forAffected(ctx context.Context, tx *sql.Tx, table string, apply func(string) error) error {
	last := ""
	for {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM `+table+` WHERE id>? ORDER BY id LIMIT 256`, last)
		if err != nil {
			return errors.New("activitystore: affected parents unavailable")
		}
		ids := make([]string, 0, 256)
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				break
			}
			ids = append(ids, id)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return errors.New("activitystore: affected parents unavailable")
		}
		if len(ids) == 0 {
			return nil
		}
		for _, id := range ids {
			if err = apply(id); err != nil {
				return err
			}
		}
		last = ids[len(ids)-1]
	}
}
