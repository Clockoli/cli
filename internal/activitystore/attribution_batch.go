//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// AttributionBatch is one actual inference call. ContextID is the caller's
// opaque fingerprint of the entire batch/source/scope/candidate-set context.
// Case IDs distinguish the same task offered in different cases. Choices and
// task identities must be keyed IDs, never source excerpts or raw task text.
type AttributionBatch struct {
	ID, ContextID, ModelID, PromptVersion string
	InputTokens, OutputTokens             int64
	Cases                                 []AttributionBatchCase
}
type AttributionBatchCase struct {
	ID     string
	Offers []AttributionBatchOffer
}
type AttributionBatchOffer struct {
	TaskID       string
	TaskRevision int64
	ChoiceID     string
}

const maxAttributionBatchCases = 128
const maxAttributionBatchOffers = 8192

// Pending usage binds the exact offered case/revision set without storing any
// source text. A completed batch uses its ordinary context ID instead.
func (s *Store) pendingBatchContext(batch AttributionBatch) string {
	type offer struct {
		TaskID       string
		TaskRevision int64
	}
	type caseKey struct {
		ID     string
		Offers []offer
	}
	cases := make([]caseKey, len(batch.Cases))
	for i, c := range batch.Cases {
		cases[i] = caseKey{ID: c.ID, Offers: make([]offer, len(c.Offers))}
		for j, o := range c.Offers {
			cases[i].Offers[j] = offer{o.TaskID, o.TaskRevision}
		}
	}
	raw, _ := json.Marshal(cases) // bounded validated IDs and slice sizes
	return s.ScopedID("attribution-batch-pending-usage-v1", batch.ContextID, string(raw))
}

// SaveAttributionUsage preserves measured cost even when task revisions change
// before choices can be published. An identical retry is create-once.
func (s *Store) SaveAttributionUsage(ctx context.Context, batch AttributionBatch) error {
	if _, err := s.batchKeys(batch, true); err != nil {
		return err
	}
	pending := s.pendingBatchContext(batch)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: usage begin failed")
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO attribution_usage(id,context_id,model_id,prompt_version,input_tokens,output_tokens) VALUES(?,?,?,?,?,?)`, batch.ID, pending, batch.ModelID, batch.PromptVersion, batch.InputTokens, batch.OutputTokens); err != nil {
		return errors.New("activitystore: usage write failed")
	}
	var old AttributionBatch
	if err := tx.QueryRowContext(ctx, `SELECT context_id,model_id,prompt_version,input_tokens,output_tokens FROM attribution_usage WHERE id=?`, batch.ID).Scan(&old.ContextID, &old.ModelID, &old.PromptVersion, &old.InputTokens, &old.OutputTokens); err != nil {
		return errors.New("activitystore: usage read failed")
	}
	if old.ContextID != pending && old.ContextID != batch.ContextID || old.ModelID != batch.ModelID || old.PromptVersion != batch.PromptVersion || old.InputTokens != batch.InputTokens || old.OutputTokens != batch.OutputTokens {
		return ErrConflict
	}
	if err := tx.Commit(); err != nil {
		return errors.New("activitystore: usage commit failed")
	}
	return nil
}

func (s *Store) batchKeys(batch AttributionBatch, requireChoices bool) (map[string][2]int, error) {
	if !digest(batch.ID) || !digest(batch.ContextID) || !validLabel(batch.ModelID) || !validLabel(batch.PromptVersion) || batch.InputTokens < 0 || batch.OutputTokens < 0 || len(batch.Cases) == 0 || len(batch.Cases) > maxAttributionBatchCases {
		return nil, errors.New("activitystore: invalid attribution batch")
	}
	keys := make(map[string][2]int)
	cases := make(map[string]bool)
	for i, c := range batch.Cases {
		if !digest(c.ID) || cases[c.ID] || len(c.Offers) == 0 {
			return nil, errors.New("activitystore: invalid attribution batch case")
		}
		cases[c.ID] = true
		contextID := s.ScopedID("attribution-batch-case-v1", batch.ContextID, c.ID)
		for j, o := range c.Offers {
			if !digest(o.TaskID) || o.TaskRevision <= 0 || requireChoices && !digest(o.ChoiceID) || !requireChoices && o.ChoiceID != "" {
				return nil, errors.New("activitystore: invalid attribution batch offer")
			}
			key := contextID + o.TaskID
			if _, ok := keys[key]; ok {
				return nil, errors.New("activitystore: duplicate attribution batch offer")
			}
			keys[key] = [2]int{i, j}
			if len(keys) > maxAttributionBatchOffers {
				return nil, errors.New("activitystore: attribution batch too large")
			}
		}
	}
	return keys, nil
}

// SaveAttributionBatch durably records all case selections and measured usage in
// one SQLite transaction. An identical retry is idempotent; changes conflict.
func (s *Store) SaveAttributionBatch(ctx context.Context, batch AttributionBatch) error {
	keys, err := s.batchKeys(batch, true)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: batch begin failed")
	}
	defer tx.Rollback()
	var old AttributionBatch
	err = tx.QueryRowContext(ctx, `SELECT context_id,model_id,prompt_version,input_tokens,output_tokens FROM attribution_usage WHERE id=?`, batch.ID).Scan(&old.ContextID, &old.ModelID, &old.PromptVersion, &old.InputTokens, &old.OutputTokens)
	if err == nil {
		if old.ModelID != batch.ModelID || old.PromptVersion != batch.PromptVersion || old.InputTokens != batch.InputTokens || old.OutputTokens != batch.OutputTokens {
			return ErrConflict
		}
		if old.ContextID == batch.ContextID {
			if err = compareBatchRows(ctx, tx, s, batch, keys, true, true); err != nil {
				return err
			}
			if err = tx.Commit(); err != nil {
				return errors.New("activitystore: batch commit failed")
			}
			return nil
		}
		if old.ContextID != s.pendingBatchContext(batch) {
			return ErrConflict
		}
		var rows int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM attribution_predictions WHERE invocation_id=?`, batch.ID).Scan(&rows); err != nil || rows != 0 {
			return ErrConflict
		}
		if _, err := tx.ExecContext(ctx, `UPDATE attribution_usage SET context_id=? WHERE id=? AND context_id=?`, batch.ContextID, batch.ID, old.ContextID); err != nil {
			return ErrConflict
		}
	} else {
		if !errors.Is(err, sql.ErrNoRows) {
			return errors.New("activitystore: batch usage read failed")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO attribution_usage(id,context_id,model_id,prompt_version,input_tokens,output_tokens) VALUES(?,?,?,?,?,?)`, batch.ID, batch.ContextID, batch.ModelID, batch.PromptVersion, batch.InputTokens, batch.OutputTokens); err != nil {
			return errors.New("activitystore: batch usage write failed")
		}
	}
	for _, c := range batch.Cases {
		caseContext := s.ScopedID("attribution-batch-case-v1", batch.ContextID, c.ID)
		for _, o := range c.Offers {
			r, e := tx.ExecContext(ctx, `INSERT INTO attribution_predictions(context_id,candidate_id,model_id,prompt_version,task_revision,choice_id,invocation_id) SELECT ?,id,?,?,revision,?,? FROM attribution_tasks WHERE id=? AND revision=?`, caseContext, batch.ModelID, batch.PromptVersion, o.ChoiceID, batch.ID, o.TaskID, o.TaskRevision)
			if e != nil {
				return ErrConflict
			}
			n, e := r.RowsAffected()
			if e != nil || n != 1 {
				return ErrConflict
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: batch commit failed")
	}
	return nil
}

// ReadAttributionBatch retrieves the exact durable selections after a restart.
// The request names the invocation, context, model, prompt and every case/offer
// with its revision; ChoiceID must be empty. No partial match is returned.
func (s *Store) ReadAttributionBatch(ctx context.Context, query AttributionBatch) (AttributionBatch, bool, error) {
	return s.readAttributionBatch(ctx, query, true)
}

// ReadOriginalInvocation verifies every recorded choice and usage field
// against its original revision. It cannot authorize a new publication.
// Each reused case must independently validate current task dependencies.
func (s *Store) ReadOriginalInvocation(ctx context.Context, query AttributionBatch) (AttributionBatch, bool, error) {
	return s.readAttributionBatch(ctx, query, false)
}
func (s *Store) readAttributionBatch(ctx context.Context, query AttributionBatch, requireCurrent bool) (AttributionBatch, bool, error) {
	keys, err := s.batchKeys(query, false)
	if err != nil {
		return AttributionBatch{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return AttributionBatch{}, false, errors.New("activitystore: batch read begin failed")
	}
	defer tx.Rollback()
	result := query
	err = tx.QueryRowContext(ctx, `SELECT context_id,model_id,prompt_version,input_tokens,output_tokens FROM attribution_usage WHERE id=?`, query.ID).Scan(&result.ContextID, &result.ModelID, &result.PromptVersion, &result.InputTokens, &result.OutputTokens)
	if errors.Is(err, sql.ErrNoRows) {
		return AttributionBatch{}, false, nil
	}
	if err != nil {
		return AttributionBatch{}, false, errors.New("activitystore: batch usage read failed")
	}
	if result.ContextID == s.pendingBatchContext(query) && result.ModelID == query.ModelID && result.PromptVersion == query.PromptVersion {
		var rows int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM attribution_predictions WHERE invocation_id=?`, query.ID).Scan(&rows); err != nil || rows != 0 {
			return AttributionBatch{}, false, ErrConflict
		}
		// Usage alone proves an invocation happened, not that another call is
		// safe. The caller may recover only its exact validated result file.
		return AttributionBatch{}, false, ErrConflict
	}
	if result.ContextID != query.ContextID || result.ModelID != query.ModelID || result.PromptVersion != query.PromptVersion {
		return AttributionBatch{}, false, ErrConflict
	}
	result.Cases = make([]AttributionBatchCase, len(query.Cases))
	for i, c := range query.Cases {
		result.Cases[i] = AttributionBatchCase{ID: c.ID, Offers: append([]AttributionBatchOffer(nil), c.Offers...)}
	}
	if err = compareBatchRows(ctx, tx, s, result, keys, false, requireCurrent); err != nil {
		return AttributionBatch{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return AttributionBatch{}, false, errors.New("activitystore: batch read commit failed")
	}
	return result, true, nil
}

func compareBatchRows(ctx context.Context, tx *sql.Tx, s *Store, batch AttributionBatch, keys map[string][2]int, replay, requireCurrent bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT p.context_id,p.candidate_id,p.task_revision,p.choice_id,p.model_id,p.prompt_version,t.revision FROM attribution_predictions p LEFT JOIN attribution_tasks t ON t.id=p.candidate_id WHERE p.invocation_id=?`, batch.ID)
	if err != nil {
		return errors.New("activitystore: batch predictions read failed")
	}
	seen := make(map[string]bool, len(keys))
	conflict := false
	for rows.Next() {
		var contextID, id, choice, model, prompt string
		var revision int64
		var current sql.NullInt64
		if err = rows.Scan(&contextID, &id, &revision, &choice, &model, &prompt, &current); err != nil {
			break
		}
		key := contextID + id
		at, ok := keys[key]
		if !ok || seen[key] || model != batch.ModelID || prompt != batch.PromptVersion || (requireCurrent && (!current.Valid || current.Int64 != revision)) || batch.Cases[at[0]].Offers[at[1]].TaskRevision != revision || !digest(choice) {
			conflict = true
			break
		}
		if replay && batch.Cases[at[0]].Offers[at[1]].ChoiceID != choice {
			conflict = true
			break
		}
		if !replay {
			batch.Cases[at[0]].Offers[at[1]].ChoiceID = choice
		}
		seen[key] = true
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return errors.New("activitystore: batch predictions read failed")
	}
	if conflict || len(seen) != len(keys) {
		return ErrConflict
	}
	return nil
}
