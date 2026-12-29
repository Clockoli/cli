//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Callers supply bounded excerpts. Only keyed fingerprints and keyed lexical
// terms are persisted; read APIs return opaque IDs, never source text.
type IndexedActivity struct {
	ID   string `json:"id"`
	Text string `json:"-"`
}

// RankedActivityHit exposes only opaque identity and keyed FTS5 relevance.
type RankedActivityHit struct {
	IndexedActivity
	Rank  int
	Score float64
	Exact bool
}
type AttributionTask struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Text     string `json:"-"`
}
type RankedTaskHit struct {
	AttributionTask
	Rank  int
	Score float64
	Exact bool
}
type AttributionSegment struct {
	ID           string `json:"id"`
	SourceID     string `json:"source_id"`
	StartMS      int64  `json:"start_ms"`
	EndMS        int64  `json:"end_ms"`
	TaskID       string `json:"task_id"`
	TaskRevision int64  `json:"task_revision"`
}
type AttributionPrediction struct {
	ContextID     string `json:"context_id"`
	CandidateID   string `json:"candidate_id"`
	ModelID       string `json:"model_id"`
	PromptVersion string `json:"prompt_version"`
	TaskRevision  int64  `json:"task_revision"`
	ChoiceID      string `json:"choice_id"`
	Manual        bool   `json:"manual"`
}

// AttributionInvocation is one provider call. Its keyed ID is stable across
// retries; usage belongs to the call even if it produces no decisions.
type AttributionInvocation struct {
	ID            string
	ContextID     string
	ModelID       string
	PromptVersion string
	InputTokens   int64
	OutputTokens  int64
	Predictions   []AttributionPrediction
}

func validIndexText(v string) bool {
	return len(v) > 0 && len(v) <= 2048 && utf8.ValidString(v) && !strings.ContainsRune(v, 0)
}
func validLabel(v string) bool {
	if len(v) == 0 || len(v) > 96 {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}
func limit(n int) bool { return n > 0 && n <= 100 }
func lexicalWords(text string) []string {
	var words []string
	var word []rune
	flush := func() {
		if len(word) > 0 {
			words = append(words, strings.ToLower(string(word)))
			word = word[:0]
		}
	}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			word = append(word, r)
		} else {
			flush()
		}
	}
	flush()
	return words
}
func (s *Store) lexicalIndex(text string) string {
	words := lexicalWords(text)
	for i, word := range words {
		words[i] = s.ScopedID("attribution-lexical-v1", word)
	}
	return strings.Join(words, " ")
}
func (s *Store) lexicalQuery(text string) string {
	words := lexicalWords(text)
	for i, word := range words {
		words[i] = `"` + s.ScopedID("attribution-lexical-v1", word) + `"`
	}
	return strings.Join(words, " AND ")
}
func sourceCAS(ctx context.Context, tx *sql.Tx, id string, want CursorState) error {
	var got CursorState
	err := tx.QueryRowContext(ctx, `SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, id).Scan(&got.Generation, &got.Offset, &got.Fingerprint, &got.Status, &got.SourceSize, &got.SourceIdentity)
	if errors.Is(err, sql.ErrNoRows) || err == nil && got != want {
		return ErrConflict
	}
	if err != nil {
		return errors.New("activitystore: source read failed")
	}
	return nil
}

// ReplaceIndexedActivities atomically replaces a complete-at-EOF source's
// keyed FTS generation. Source CAS rejects stale reads; publication deletes
// old derived rows.
func (s *Store) ReplaceIndexedActivities(ctx context.Context, sourceID string, expected CursorState, items []IndexedActivity) error {
	if !digest(sourceID) || !digest(expected.Fingerprint) || len(items) > 10000 {
		return errors.New("activitystore: invalid index batch")
	}
	if expected.Status != "complete" || expected.Offset != expected.SourceSize {
		return ErrConflict
	}
	seen := map[string]bool{}
	expectedText := make(map[string]string, len(items))
	for _, a := range items {
		if !digest(a.ID) || seen[a.ID] || !validIndexText(a.Text) {
			return errors.New("activitystore: invalid indexed activity")
		}
		seen[a.ID] = true
		expectedText[a.ID] = s.ScopedID("attribution-text-v1", a.Text)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: index begin failed")
	}
	defer tx.Rollback()
	if err = sourceCAS(ctx, tx, sourceID, expected); err != nil {
		return err
	}
	// A stable source and identical keyed terms already have a complete FTS
	// generation. Preserve its rowids instead of deleting and rebuilding it on
	// every reconciliation run. Rebuild if any row/cursor or FTS row is missing.
	rows, err := tx.QueryContext(ctx, `SELECT id,text,generation,offset,fingerprint,status,source_size,source_identity FROM attribution_activities WHERE source_id=?`, sourceID)
	if err != nil {
		return errors.New("activitystore: index comparison failed")
	}
	unchanged := true
	count := 0
	for rows.Next() {
		var id, text string
		var prior CursorState
		if rows.Scan(&id, &text, &prior.Generation, &prior.Offset, &prior.Fingerprint, &prior.Status, &prior.SourceSize, &prior.SourceIdentity) != nil {
			rows.Close()
			return errors.New("activitystore: index comparison failed")
		}
		if expectedText[id] != text || prior != expected {
			unchanged = false
		}
		count++
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return errors.New("activitystore: index comparison failed")
	}
	rows.Close()
	if unchanged && count == len(items) {
		var indexed int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM attribution_activity_fts f JOIN attribution_activities a ON a.rowid=f.rowid WHERE a.source_id=?`, sourceID).Scan(&indexed); err != nil {
			return errors.New("activitystore: index comparison failed")
		}
		if indexed == count {
			return nil
		}
	}
	// A changed sanitized direct-user excerpt can keep the collector cursor
	// unchanged (notably for a mutable SQLite snapshot). Invalidate cached
	// classifications in the same transaction as the keyed FTS replacement.
	// The source trigger removes the whole search index on an append.
	// Rebuilding that empty index does not change already sealed turns.
	// Admit only a per-decision proof at this exact, authenticated EOF.
	// Replacing an existing changed excerpt still invalidates the source.
	if _, err = tx.ExecContext(ctx, `DELETE FROM reconciliation_decisions AS d
        WHERE d.source_id=?1 AND NOT EXISTS(
          SELECT 1 FROM sources s JOIN codex_append_proofs proof ON proof.decision_id=d.id
          WHERE ?2=0 AND s.source_id=d.source_id AND s.harness IN ('codex','claude') AND s.type='jsonl'
          AND s.generation=d.source_generation AND s.source_identity=d.source_identity
          AND s.status='complete' AND s.offset=s.source_size AND s.offset>d.source_size
          AND proof.fingerprint=s.fingerprint AND proof.size=s.offset)`, sourceID, count); err != nil {
		return errors.New("activitystore: index invalidation failed")
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM attribution_activities WHERE source_id=?`, sourceID); err != nil {
		return errors.New("activitystore: index replacement failed")
	}
	for _, a := range items {
		result, e := tx.ExecContext(ctx, `INSERT INTO attribution_activities(id,source_id,generation,fingerprint,offset,status,source_size,source_identity,text) VALUES(?,?,?,?,?,?,?,?,?)`, a.ID, sourceID, expected.Generation, expected.Fingerprint, expected.Offset, expected.Status, expected.SourceSize, expected.SourceIdentity, s.ScopedID("attribution-text-v1", a.Text))
		if e != nil {
			return errors.New("activitystore: index replacement failed")
		}
		row, e := result.LastInsertId()
		if e != nil {
			return errors.New("activitystore: index replacement failed")
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO attribution_activity_fts(rowid,text) VALUES(?,?)`, row, s.lexicalIndex(a.Text)); e != nil {
			return errors.New("activitystore: index replacement failed")
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: index commit failed")
	}
	return nil
}
func (s *Store) ListActivities(ctx context.Context, n int) ([]IndexedActivity, error) {
	return s.activityQuery(ctx, "", n)
}
func (s *Store) SearchActivities(ctx context.Context, query string, n int) ([]IndexedActivity, error) {
	return s.activityQuery(ctx, query, n)
}

// SearchRankedActivities keeps independently verified exact IDs outside the
// lexical budget. Missing/stale exact IDs are not returned. Truncated means
// there is at least one more non-exact FTS match beyond the budget.
func (s *Store) SearchRankedActivities(ctx context.Context, query string, budget int, exactIDs []string) ([]RankedActivityHit, bool, error) {
	if err := validateRankedQuery(query, budget, exactIDs); err != nil {
		return nil, false, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, errors.New("activitystore: ranked activity begin failed")
	}
	defer tx.Rollback()
	out := []RankedActivityHit{}
	for _, id := range exactIDs {
		var found string
		err := tx.QueryRowContext(ctx, `SELECT a.id FROM attribution_activities a JOIN sources s ON s.source_id=a.source_id AND s.generation=a.generation AND s.fingerprint=a.fingerprint AND s.offset=a.offset AND s.status=a.status AND s.source_size=a.source_size AND s.source_identity=a.source_identity WHERE a.id=?`, id).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, false, errors.New("activitystore: exact activity read failed")
		}
		out = append(out, RankedActivityHit{IndexedActivity: IndexedActivity{ID: found}, Exact: true})
	}
	truncated := false
	if term := s.lexicalQuery(query); term != "" {
		statement := `SELECT a.id,bm25(attribution_activity_fts) FROM attribution_activity_fts JOIN attribution_activities a ON a.rowid=attribution_activity_fts.rowid JOIN sources s ON s.source_id=a.source_id AND s.generation=a.generation AND s.fingerprint=a.fingerprint AND s.offset=a.offset AND s.status=a.status AND s.source_size=a.source_size AND s.source_identity=a.source_identity WHERE attribution_activity_fts MATCH ?`
		args := []any{term}
		statement, args = excludeExact(statement, args, "a.id", exactIDs)
		statement += ` ORDER BY bm25(attribution_activity_fts),a.id LIMIT ?`
		args = append(args, budget+1)
		rows, e := tx.QueryContext(ctx, statement, args...)
		if e != nil {
			return nil, false, errors.New("activitystore: ranked activity query failed")
		}
		rank := 0
		for rows.Next() {
			var h RankedActivityHit
			if rows.Scan(&h.ID, &h.Score) != nil || !digest(h.ID) {
				rows.Close()
				return nil, false, errors.New("activitystore: invalid ranked activity")
			}
			if rank >= budget {
				truncated = true
				break
			}
			rank++
			h.Rank = rank
			out = append(out, h)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, false, errors.New("activitystore: ranked activity query failed")
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, false, errors.New("activitystore: ranked activity read failed")
	}
	return out, truncated, nil
}

func validateRankedQuery(query string, budget int, exactIDs []string) error {
	if budget < 0 || budget > 200 || len(query) > 256 || !utf8.ValidString(query) || len(exactIDs) > 500 {
		return errors.New("activitystore: invalid ranked query")
	}
	seen := map[string]bool{}
	for _, id := range exactIDs {
		if !digest(id) || seen[id] {
			return errors.New("activitystore: invalid exact ID")
		}
		seen[id] = true
	}
	return nil
}
func excludeExact(statement string, args []any, column string, ids []string) (string, []any) {
	if len(ids) > 0 {
		statement += ` AND ` + column + ` NOT IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	return statement, args
}

// Query words are independently keyed and quoted, never interpreted as FTS
// operators. Punctuation-only queries return no results.
func (s *Store) activityQuery(ctx context.Context, q string, n int) ([]IndexedActivity, error) {
	if !limit(n) || len(q) > 256 || !utf8.ValidString(q) {
		return nil, errors.New("activitystore: invalid activity query")
	}
	statement := `SELECT a.id FROM attribution_activities a JOIN sources s ON s.source_id=a.source_id AND s.generation=a.generation AND s.fingerprint=a.fingerprint AND s.offset=a.offset AND s.status=a.status AND s.source_size=a.source_size AND s.source_identity=a.source_identity`
	args := []any{}
	if q != "" {
		term := s.lexicalQuery(q)
		if term == "" {
			return []IndexedActivity{}, nil
		}
		statement += ` JOIN attribution_activity_fts f ON f.rowid=a.rowid WHERE attribution_activity_fts MATCH ?`
		args = append(args, term)
	}
	statement += ` ORDER BY a.id LIMIT ?`
	args = append(args, n)
	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, errors.New("activitystore: activity query failed")
	}
	defer rows.Close()
	out := []IndexedActivity{}
	for rows.Next() {
		var a IndexedActivity
		if rows.Scan(&a.ID) != nil || !digest(a.ID) {
			return nil, errors.New("activitystore: invalid activity ID")
		}
		out = append(out, a)
	}
	if rows.Err() != nil {
		return nil, errors.New("activitystore: activity query failed")
	}
	return out, nil
}

// UpsertAttributionTask compares the expected revision (0 for insert).
// Identical text is a no-op; changed text advances the cache revision.
func (s *Store) UpsertAttributionTask(ctx context.Context, task AttributionTask, expected int64) (int64, error) {
	if !digest(task.ID) || !validIndexText(task.Text) || expected < 0 {
		return 0, errors.New("activitystore: invalid task")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, errors.New("activitystore: task begin failed")
	}
	defer tx.Rollback()
	var row int64
	var current int64
	var text string
	err = tx.QueryRowContext(ctx, `SELECT rowid,revision,text FROM attribution_tasks WHERE id=?`, task.ID).Scan(&row, &current, &text)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, errors.New("activitystore: task read failed")
	}
	if err == nil && current != expected || errors.Is(err, sql.ErrNoRows) && expected != 0 {
		return 0, ErrConflict
	}
	if err == nil && text == s.ScopedID("attribution-text-v1", task.Text) {
		if err = tx.Commit(); err != nil {
			return 0, errors.New("activitystore: task commit failed")
		}
		return current, nil
	}
	revision := expected + 1
	if errors.Is(err, sql.ErrNoRows) {
		r, e := tx.ExecContext(ctx, `INSERT INTO attribution_tasks(id,revision,text) VALUES(?,?,?)`, task.ID, revision, s.ScopedID("attribution-text-v1", task.Text))
		if e != nil {
			return 0, errors.New("activitystore: task write failed")
		}
		row, e = r.LastInsertId()
		if e != nil {
			return 0, errors.New("activitystore: task write failed")
		}
	} else {
		if _, err = tx.ExecContext(ctx, `UPDATE attribution_tasks SET revision=?,text=? WHERE id=?`, revision, s.ScopedID("attribution-text-v1", task.Text), task.ID); err != nil {
			return 0, errors.New("activitystore: task write failed")
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM attribution_task_fts WHERE rowid=?`, row); err != nil {
			return 0, errors.New("activitystore: task write failed")
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO attribution_task_fts(rowid,text) VALUES(?,?)`, row, s.lexicalIndex(task.Text)); err != nil {
		return 0, errors.New("activitystore: task index failed")
	}
	if err = tx.Commit(); err != nil {
		return 0, errors.New("activitystore: task commit failed")
	}
	return revision, nil
}

// AttributionTaskRevision looks up one keyed task without a list cap. The
// caller must still supply the revision to the optimistic upsert.
func (s *Store) AttributionTaskRevision(ctx context.Context, id string) (int64, bool, error) {
	if !digest(id) {
		return 0, false, errors.New("activitystore: invalid task ID")
	}
	var revision int64
	err := s.db.QueryRowContext(ctx, `SELECT revision FROM attribution_tasks WHERE id=?`, id).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, errors.New("activitystore: task read failed")
	}
	return revision, true, nil
}
func (s *Store) ListAttributionTasks(ctx context.Context, n int) ([]AttributionTask, error) {
	return s.taskQuery(ctx, "", n)
}
func (s *Store) SearchAttributionTasks(ctx context.Context, q string, n int) ([]AttributionTask, error) {
	return s.taskQuery(ctx, q, n)
}

// SearchRankedAttributionTasks ranks keyed task terms with exact IDs outside budget.
func (s *Store) SearchRankedAttributionTasks(ctx context.Context, query string, budget int, exactIDs []string) ([]RankedTaskHit, bool, error) {
	return s.searchRankedAttributionTasks(ctx, query, budget, exactIDs, nil)
}

// SearchRankedAttributionTasksEligible filters a bounded task allowlist before
// applying the FTS limit, rather than losing hits to unrelated catalog tasks.
func (s *Store) SearchRankedAttributionTasksEligible(ctx context.Context, query string, budget int, eligibleIDs []string) ([]RankedTaskHit, bool, error) {
	if len(eligibleIDs) == 0 || len(eligibleIDs) > 20 || validateRankedQuery(query, budget, eligibleIDs) != nil {
		return nil, false, errors.New("activitystore: invalid eligible task query")
	}
	return s.searchRankedAttributionTasks(ctx, query, budget, nil, eligibleIDs)
}

func (s *Store) searchRankedAttributionTasks(ctx context.Context, query string, budget int, exactIDs, eligibleIDs []string) ([]RankedTaskHit, bool, error) {
	if err := validateRankedQuery(query, budget, exactIDs); err != nil {
		return nil, false, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, errors.New("activitystore: ranked task begin failed")
	}
	defer tx.Rollback()
	out := []RankedTaskHit{}
	for _, id := range exactIDs {
		var h RankedTaskHit
		err = tx.QueryRowContext(ctx, `SELECT id,revision FROM attribution_tasks WHERE id=?`, id).Scan(&h.ID, &h.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, false, errors.New("activitystore: exact task read failed")
		}
		h.Exact = true
		out = append(out, h)
	}
	truncated := false
	if term := s.lexicalQuery(query); term != "" {
		statement := `SELECT t.id,t.revision,bm25(attribution_task_fts) FROM attribution_task_fts JOIN attribution_tasks t ON t.rowid=attribution_task_fts.rowid WHERE attribution_task_fts MATCH ?`
		args := []any{term}
		if len(eligibleIDs) > 0 {
			statement += ` AND t.id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(eligibleIDs)), ",") + `)`
			for _, id := range eligibleIDs {
				args = append(args, id)
			}
		}
		statement, args = excludeExact(statement, args, "t.id", exactIDs)
		statement += ` ORDER BY bm25(attribution_task_fts),t.id LIMIT ?`
		args = append(args, budget+1)
		rows, e := tx.QueryContext(ctx, statement, args...)
		if e != nil {
			return nil, false, errors.New("activitystore: ranked task query failed")
		}
		rank := 0
		for rows.Next() {
			var h RankedTaskHit
			if rows.Scan(&h.ID, &h.Revision, &h.Score) != nil || !digest(h.ID) || h.Revision <= 0 {
				rows.Close()
				return nil, false, errors.New("activitystore: invalid ranked task")
			}
			if rank >= budget {
				truncated = true
				break
			}
			rank++
			h.Rank = rank
			out = append(out, h)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, false, errors.New("activitystore: ranked task query failed")
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, false, errors.New("activitystore: ranked task read failed")
	}
	return out, truncated, nil
}
func (s *Store) taskQuery(ctx context.Context, q string, n int) ([]AttributionTask, error) {
	if !limit(n) || len(q) > 256 || !utf8.ValidString(q) {
		return nil, errors.New("activitystore: invalid task query")
	}
	statement := `SELECT t.id,t.revision FROM attribution_tasks t`
	args := []any{}
	if q != "" {
		term := s.lexicalQuery(q)
		if term == "" {
			return []AttributionTask{}, nil
		}
		statement += ` JOIN attribution_task_fts f ON f.rowid=t.rowid WHERE attribution_task_fts MATCH ?`
		args = append(args, term)
	}
	statement += ` ORDER BY t.id LIMIT ?`
	args = append(args, n)
	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, errors.New("activitystore: task query failed")
	}
	defer rows.Close()
	out := []AttributionTask{}
	for rows.Next() {
		var t AttributionTask
		if rows.Scan(&t.ID, &t.Revision) != nil || !digest(t.ID) || t.Revision <= 0 {
			return nil, errors.New("activitystore: invalid task ID")
		}
		out = append(out, t)
	}
	if rows.Err() != nil {
		return nil, errors.New("activitystore: task query failed")
	}
	return out, nil
}

// ReplaceAttributionSegments atomically publishes assignments under source and
// task revisions. Historical rows are removed only for this source; stale source
// generations and revised tasks are hidden at read time.
func (s *Store) ReplaceAttributionSegments(ctx context.Context, sourceID string, expected CursorState, segments []AttributionSegment) error {
	if !digest(sourceID) || !digest(expected.Fingerprint) || len(segments) > 10000 {
		return errors.New("activitystore: invalid segment batch")
	}
	if expected.Status != "complete" || expected.Offset != expected.SourceSize {
		return ErrConflict
	}
	seen := map[string]bool{}
	for _, v := range segments {
		if !digest(v.ID) || seen[v.ID] || v.SourceID != sourceID || !digest(v.TaskID) || v.TaskRevision <= 0 || v.StartMS < 0 || v.EndMS <= v.StartMS {
			return errors.New("activitystore: invalid segment")
		}
		seen[v.ID] = true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: segment begin failed")
	}
	defer tx.Rollback()
	if err = sourceCAS(ctx, tx, sourceID, expected); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM attribution_segments WHERE source_id=?`, sourceID); err != nil {
		return errors.New("activitystore: segment replacement failed")
	}
	for _, v := range segments {
		// A segment must be anchored in this exact source's native evidence
		// and an imported interval for the proposed task. A matching cursor
		// alone does not authorize arbitrary historical assignments.
		var evidence, interval int
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM observations WHERE source_id=? AND timestamp_ms>=? AND timestamp_ms<?)`, sourceID, v.StartMS, v.EndMS).Scan(&evidence); err != nil {
			return errors.New("activitystore: segment evidence unavailable")
		}
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM time_entries WHERE task_id=? AND start_ms<=? AND end_ms>=?)`, v.TaskID, v.StartMS, v.EndMS).Scan(&interval); err != nil {
			return errors.New("activitystore: segment interval unavailable")
		}
		if evidence == 0 || interval == 0 {
			return ErrConflict
		}
		r, e := tx.ExecContext(ctx, `INSERT INTO attribution_segments(id,source_id,generation,fingerprint,offset,status,source_size,source_identity,start_ms,end_ms,task_id,task_revision) SELECT ?,?,?,?,?,?,?,?,?,?,id,revision FROM attribution_tasks WHERE id=? AND revision=?`, v.ID, sourceID, expected.Generation, expected.Fingerprint, expected.Offset, expected.Status, expected.SourceSize, expected.SourceIdentity, v.StartMS, v.EndMS, v.TaskID, v.TaskRevision)
		if e != nil {
			return errors.New("activitystore: segment replacement failed")
		}
		count, e := r.RowsAffected()
		if e != nil || count != 1 {
			return ErrConflict
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: segment commit failed")
	}
	return nil
}
func (s *Store) ListAttributionSegments(ctx context.Context, n int) ([]AttributionSegment, error) {
	if !limit(n) {
		return nil, errors.New("activitystore: invalid segment limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.source_id,a.start_ms,a.end_ms,a.task_id,a.task_revision FROM attribution_segments a JOIN sources s ON s.source_id=a.source_id AND s.generation=a.generation AND s.fingerprint=a.fingerprint AND s.offset=a.offset AND s.status=a.status AND s.source_size=a.source_size AND s.source_identity=a.source_identity JOIN attribution_tasks t ON t.id=a.task_id AND t.revision=a.task_revision ORDER BY a.id LIMIT ?`, n)
	if err != nil {
		return nil, errors.New("activitystore: segment query failed")
	}
	defer rows.Close()
	out := []AttributionSegment{}
	for rows.Next() {
		var v AttributionSegment
		if rows.Scan(&v.ID, &v.SourceID, &v.StartMS, &v.EndMS, &v.TaskID, &v.TaskRevision) != nil {
			return nil, errors.New("activitystore: segment query failed")
		}
		out = append(out, v)
	}
	if rows.Err() != nil {
		return nil, errors.New("activitystore: segment query failed")
	}
	return out, nil
}

func validPrediction(p AttributionPrediction) bool {
	return digest(p.ContextID) && digest(p.CandidateID) && digest(p.ChoiceID) && validLabel(p.ModelID) && validLabel(p.PromptVersion) && p.TaskRevision > 0 && !p.Manual
}

// SaveAttributionInvocation atomically stores one call's usage and all its
// decisions. An identical replay is harmless; a partial or changed replay
// conflicts. No task, choice or source content is stored here.
func (s *Store) SaveAttributionInvocation(ctx context.Context, call AttributionInvocation) error {
	if !digest(call.ID) || !digest(call.ContextID) || !validLabel(call.ModelID) || !validLabel(call.PromptVersion) || call.InputTokens < 0 || call.OutputTokens < 0 || len(call.Predictions) > 100 {
		return errors.New("activitystore: invalid invocation")
	}
	seen := make(map[struct {
		id       string
		revision int64
	}]bool, len(call.Predictions))
	for _, p := range call.Predictions {
		key := struct {
			id       string
			revision int64
		}{p.CandidateID, p.TaskRevision}
		if !validPrediction(p) || p.ContextID != call.ContextID || p.ModelID != call.ModelID || p.PromptVersion != call.PromptVersion || seen[key] {
			return errors.New("activitystore: invalid invocation decision")
		}
		seen[key] = true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: invocation begin failed")
	}
	defer tx.Rollback()
	var stored AttributionInvocation
	err = tx.QueryRowContext(ctx, `SELECT context_id,model_id,prompt_version,input_tokens,output_tokens FROM attribution_usage WHERE id=?`, call.ID).Scan(&stored.ContextID, &stored.ModelID, &stored.PromptVersion, &stored.InputTokens, &stored.OutputTokens)
	if err == nil {
		if stored.ContextID != call.ContextID || stored.ModelID != call.ModelID || stored.PromptVersion != call.PromptVersion || stored.InputTokens != call.InputTokens || stored.OutputTokens != call.OutputTokens {
			return ErrConflict
		}
		rows, e := tx.QueryContext(ctx, `SELECT candidate_id,task_revision,choice_id FROM attribution_predictions WHERE invocation_id=?`, call.ID)
		if e != nil {
			return errors.New("activitystore: invocation read failed")
		}
		matched := 0
		for rows.Next() {
			var id, choice string
			var revision int64
			if rows.Scan(&id, &revision, &choice) != nil {
				rows.Close()
				return errors.New("activitystore: invocation read failed")
			}
			found := false
			for _, p := range call.Predictions {
				if p.CandidateID == id && p.TaskRevision == revision && p.ChoiceID == choice {
					found = true
					break
				}
			}
			if !found {
				rows.Close()
				return ErrConflict
			}
			matched++
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return errors.New("activitystore: invocation read failed")
		}
		if matched != len(call.Predictions) {
			return ErrConflict
		}
		if err = tx.Commit(); err != nil {
			return errors.New("activitystore: invocation commit failed")
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return errors.New("activitystore: invocation read failed")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO attribution_usage(id,context_id,model_id,prompt_version,input_tokens,output_tokens) VALUES(?,?,?,?,?,?)`, call.ID, call.ContextID, call.ModelID, call.PromptVersion, call.InputTokens, call.OutputTokens); err != nil {
		return errors.New("activitystore: usage write failed")
	}
	for _, p := range call.Predictions {
		var current int64
		if err = tx.QueryRowContext(ctx, `SELECT revision FROM attribution_tasks WHERE id=?`, p.CandidateID).Scan(&current); errors.Is(err, sql.ErrNoRows) || err == nil && current != p.TaskRevision {
			return ErrConflict
		}
		if err != nil {
			return errors.New("activitystore: prediction task read failed")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO attribution_predictions(context_id,candidate_id,model_id,prompt_version,task_revision,choice_id,invocation_id) VALUES(?,?,?,?,?,?,?)`, p.ContextID, p.CandidateID, p.ModelID, p.PromptVersion, p.TaskRevision, p.ChoiceID, call.ID); err != nil {
			return ErrConflict
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: invocation commit failed")
	}
	return nil
}

// ReconciliationInvocation returns an exact, durable candidate selection for a
// caller-keyed publication context. Incomplete or mixed rows fail closed; the
// caller must bind that context to its source, scope, candidate set and revisions.
func (s *Store) ReconciliationInvocation(ctx context.Context, contextID, modelID, promptVersion string, candidates []AttributionPrediction) (AttributionInvocation, bool, error) {
	if !digest(contextID) || !validLabel(modelID) || !validLabel(promptVersion) || len(candidates) == 0 || len(candidates) > 100 {
		return AttributionInvocation{}, false, errors.New("activitystore: invalid invocation lookup")
	}
	want := make(map[string]int64, len(candidates))
	for _, p := range candidates {
		if !digest(p.CandidateID) || p.TaskRevision < 1 || want[p.CandidateID] != 0 {
			return AttributionInvocation{}, false, errors.New("activitystore: invalid invocation candidates")
		}
		want[p.CandidateID] = p.TaskRevision
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return AttributionInvocation{}, false, errors.New("activitystore: invocation lookup begin failed")
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT candidate_id,task_revision,choice_id,invocation_id FROM attribution_predictions WHERE context_id=? AND model_id=? AND prompt_version=?`, contextID, modelID, promptVersion)
	if err != nil {
		return AttributionInvocation{}, false, errors.New("activitystore: invocation lookup failed")
	}
	var call AttributionInvocation
	seen := map[string]bool{}
	conflict := false
	for rows.Next() {
		var p AttributionPrediction
		var invocationID string
		if err = rows.Scan(&p.CandidateID, &p.TaskRevision, &p.ChoiceID, &invocationID); err != nil {
			break
		}
		if want[p.CandidateID] != p.TaskRevision || seen[p.CandidateID] || !digest(p.ChoiceID) || !digest(invocationID) || call.ID != "" && call.ID != invocationID {
			conflict = true
			break
		}
		seen[p.CandidateID] = true
		call.ID = invocationID
		call.Predictions = append(call.Predictions, p)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return AttributionInvocation{}, false, errors.New("activitystore: invocation lookup failed")
	}
	if conflict || len(call.Predictions) != 0 && len(call.Predictions) != len(want) {
		return AttributionInvocation{}, false, ErrConflict
	}
	if len(call.Predictions) == 0 {
		return AttributionInvocation{}, false, nil
	}
	call.ContextID, call.ModelID, call.PromptVersion = contextID, modelID, promptVersion
	err = tx.QueryRowContext(ctx, `SELECT input_tokens,output_tokens FROM attribution_usage WHERE id=? AND context_id=? AND model_id=? AND prompt_version=?`, call.ID, contextID, modelID, promptVersion).Scan(&call.InputTokens, &call.OutputTokens)
	if errors.Is(err, sql.ErrNoRows) {
		return AttributionInvocation{}, false, ErrConflict
	}
	if err != nil {
		return AttributionInvocation{}, false, errors.New("activitystore: invocation usage read failed")
	}
	if err = tx.Commit(); err != nil {
		return AttributionInvocation{}, false, errors.New("activitystore: invocation lookup commit failed")
	}
	return call, true, nil
}
func (s *Store) SetAttributionOverride(ctx context.Context, contextID, choiceID string) error {
	return s.SetAttributionCandidateOverride(ctx, contextID, choiceID, choiceID)
}

// SetAttributionCandidateOverride records a manual decision only for the
// candidate being reviewed; choice may differ for an explicit rejection.
func (s *Store) SetAttributionCandidateOverride(ctx context.Context, contextID, candidateID, choiceID string) error {
	if !digest(contextID) || !digest(candidateID) || !digest(choiceID) {
		return errors.New("activitystore: invalid override")
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO attribution_overrides(context_id,candidate_id,choice_id) VALUES(?,?,?) ON CONFLICT(context_id,candidate_id) DO UPDATE SET choice_id=excluded.choice_id`, contextID, candidateID, choiceID); err != nil {
		return errors.New("activitystore: override write failed")
	}
	return nil
}
func (s *Store) ClearAttributionOverride(ctx context.Context, contextID string) error {
	if !digest(contextID) {
		return errors.New("activitystore: invalid override")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM attribution_overrides WHERE context_id=?`, contextID); err != nil {
		return errors.New("activitystore: override clear failed")
	}
	return nil
}

// ClearAttributionCandidateOverride leaves other decisions in this context intact.
func (s *Store) ClearAttributionCandidateOverride(ctx context.Context, contextID, candidateID string) error {
	if !digest(contextID) || !digest(candidateID) {
		return errors.New("activitystore: invalid override")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM attribution_overrides WHERE context_id=? AND candidate_id=?`, contextID, candidateID); err != nil {
		return errors.New("activitystore: override clear failed")
	}
	return nil
}
func (s *Store) AttributionDecision(ctx context.Context, key AttributionPrediction) (AttributionPrediction, bool, error) {
	if !digest(key.ContextID) || !digest(key.CandidateID) || !validLabel(key.ModelID) || !validLabel(key.PromptVersion) || key.TaskRevision <= 0 {
		return AttributionPrediction{}, false, errors.New("activitystore: invalid decision key")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return AttributionPrediction{}, false, errors.New("activitystore: decision begin failed")
	}
	defer tx.Rollback()
	var choice string
	err = tx.QueryRowContext(ctx, `SELECT choice_id FROM attribution_overrides WHERE context_id=? AND candidate_id=?`, key.ContextID, key.CandidateID).Scan(&choice)
	if err == nil {
		key.ChoiceID = choice
		key.Manual = true
		if err = tx.Commit(); err != nil {
			return AttributionPrediction{}, false, errors.New("activitystore: decision read failed")
		}
		return key, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AttributionPrediction{}, false, errors.New("activitystore: decision read failed")
	}
	err = tx.QueryRowContext(ctx, `SELECT p.choice_id FROM attribution_predictions p JOIN attribution_tasks t ON t.id=p.candidate_id AND t.revision=p.task_revision WHERE p.context_id=? AND p.candidate_id=? AND p.model_id=? AND p.prompt_version=? AND p.task_revision=?`, key.ContextID, key.CandidateID, key.ModelID, key.PromptVersion, key.TaskRevision).Scan(&choice)
	if errors.Is(err, sql.ErrNoRows) {
		return AttributionPrediction{}, false, nil
	}
	if err != nil {
		return AttributionPrediction{}, false, errors.New("activitystore: decision read failed")
	}
	key.ChoiceID = choice
	if err = tx.Commit(); err != nil {
		return AttributionPrediction{}, false, errors.New("activitystore: decision read failed")
	}
	return key, true, nil
}
func (s *Store) AttributionUsageTotal(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(input_tokens+output_tokens),0) FROM attribution_usage`).Scan(&n)
	if err != nil {
		return 0, errors.New("activitystore: usage read failed")
	}
	return n, nil
}

// NormalizeRepeatedTask keeps the task revision when migrating a legacy digest
// calculated from a multiset to the digest of those same distinct values.
func (s *Store) NormalizeRepeatedTask(ctx context.Context, id string, rev int64, legacy, canonical string) error {
	if !digest(id) || rev < 1 || !validIndexText(legacy) || !validIndexText(canonical) {
		return ErrConflict
	}
	_, e := s.db.ExecContext(ctx, "UPDATE attribution_tasks SET text=? WHERE id=? AND revision=? AND text=?", s.ScopedID("attribution-text-v1", canonical), id, rev, s.ScopedID("attribution-text-v1", legacy))
	return e
}
