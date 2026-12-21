//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const timeAlgorithm = "structured-v2"
const maxOverlappingTasks = 1000

type TimeMatchResult struct {
	Processed int64 `json:"processed"`
	Remaining int64 `json:"remaining"`
	Partial   bool  `json:"partial"`
}
type TimeCandidate struct {
	TaskID     string `json:"task_id"`
	Method     string `json:"method"`
	Confidence string `json:"confidence"`
}
type TimeDecisionHistory struct {
	PreviousTaskID string `json:"previous_task_id,omitempty"`
	TaskID         string `json:"task_id"`
	Action         string `json:"action"`
	UpdatedMS      int64  `json:"updated_ms"`
}
type TimeExplanation struct {
	ObservationID    string                `json:"observation_id"`
	TimestampMS      int64                 `json:"timestamp_ms"`
	Status           string                `json:"status"`
	TaskID           string                `json:"task_id,omitempty"`
	Candidates       []TimeCandidate       `json:"candidates"`
	DecisionHistory  []TimeDecisionHistory `json:"decision_history"`
	HistoryTruncated bool                  `json:"history_truncated"`
}
type TimeDecisionBrief struct {
	ObservationID  string `json:"observation_id"`
	TimestampMS    int64  `json:"timestamp_ms"`
	Status         string `json:"status"`
	CandidateCount int64  `json:"candidate_count"`
}
type TimeDecisionPage struct {
	Items       []TimeDecisionBrief `json:"items"`
	HasMore     bool                `json:"has_more"`
	NextAfterMS int64               `json:"next_after_ms"`
	NextAfterID string              `json:"next_after_id"`
}
type TimeHarnessReport struct {
	Harness      string `json:"harness"`
	Observations int64  `json:"observations"`
	Assigned     int64  `json:"assigned"`
}
type TimeReport struct {
	HumanSource                 string              `json:"human_source,omitempty"`
	AIWork                      *TaskWorkReport     `json:"ai_work,omitempty"`
	HumanTimeMS                 int64               `json:"human_time_ms"`
	Harnesses                   []TimeHarnessReport `json:"harnesses"`
	SourceOutcomes              []OutcomeSummary    `json:"source_outcomes"`
	ScopeCount                  int64               `json:"time_scopes"`
	IncompleteScopeCount        int64               `json:"last_import_partial_scopes"`
	PendingRanges               int64               `json:"pending_ranges"`
	SourceUnavailable           bool                `json:"source_unavailable"`
	PerIssueTokenUsageAvailable bool                `json:"per_issue_token_usage_available"`
	Partial                     bool                `json:"partial"`
}

func validTimeWindow(lower, upper int64) bool { return lower >= 0 && upper > lower }
func timeFailure() error                      { return errors.New("activitystore: time matching failed") }

// reconcileObservation runs within the same transaction as the durable cursor.
// Temporal coincidence alone is never evidence of a high-confidence assignment.
func (s *Store) reconcileObservation(ctx context.Context, tx *sql.Tx, id string, stamp int64) error {
	if _, e := tx.ExecContext(ctx, `DELETE FROM time_candidates WHERE obs_id=?`, id); e != nil {
		return e
	}
	tasks, e := boundedOverlappingTasks(ctx, tx, id, stamp)
	if e != nil {
		return e
	}
	repoEvidence, branchIssue, e := s.timeSourceEvidence(ctx, tx, id, stamp)
	if e != nil {
		return e
	}
	filtered := tasks[:0]
	for _, task := range tasks {
		method, confidence := "temporal_overlap", "low"
		if repoEvidence != "" {
			taskRepo, taskIssue, err := s.timeTaskEvidence(ctx, tx, task, stamp)
			if err != nil {
				return err
			}
			if taskRepo != "" && taskRepo != repoEvidence || branchIssue != "" && taskIssue != "" && branchIssue != taskIssue {
				continue // never override explicit repository/branch conflicts
			}
			if taskRepo == repoEvidence && taskIssue != "" {
				method, confidence = "repository_agreement", "medium"
				if branchIssue != "" && branchIssue == taskIssue {
					method = "repository_branch_issue"
				}
			}
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO time_candidates(obs_id,task_id,method,confidence,algorithm_version) VALUES(?,?,?,?,?)`, id, task, method, confidence, timeAlgorithm); e != nil {
			return e
		}
		filtered = append(filtered, task)
	}
	tasks = filtered
	var confirmed string
	e = tx.QueryRowContext(ctx, `SELECT m.task_id FROM manual_decisions m WHERE m.obs_id=? AND m.action='confirm' AND EXISTS (SELECT 1 FROM time_entries t JOIN time_scopes s ON s.id=t.scope_id AND s.projection='mvp' WHERE t.task_id=m.task_id)`, id).Scan(&confirmed)
	if e != nil && e != sql.ErrNoRows {
		return e
	}
	status, method, confidence := "unmatched", "temporal_overlap", "low"
	var assigned any
	if confirmed != "" {
		status, method, confidence, assigned = "assigned", "manual_confirm", "manual", confirmed
	} else if len(tasks) > 1 {
		status = "ambiguous"
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO time_assignments(obs_id,task_id,status,method,confidence,algorithm_version,updated_ms) VALUES(?,?,?,?,?,?,?) ON CONFLICT(obs_id) DO UPDATE SET task_id=excluded.task_id,status=excluded.status,method=excluded.method,confidence=excluded.confidence,algorithm_version=excluded.algorithm_version,updated_ms=excluded.updated_ms`, id, assigned, status, method, confidence, timeAlgorithm, time.Now().UnixMilli())
	return e
}

// ReconcileTime processes queued retrospective intervals before unassigned
// observations in the requested half-open rolling interval. Each bounded batch
// and its queue cursors commit atomically.
func (s *Store) ReconcileTime(ctx context.Context, lowerMS, upperMS int64, limit int) (TimeMatchResult, error) {
	var out TimeMatchResult
	if !validTimeWindow(lowerMS, upperMS) || limit < 1 || limit > 4096 {
		return out, errors.New("activitystore: invalid time window or limit")
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return out, timeFailure()
	}
	defer tx.Rollback()
	// Keyset within this transaction avoids repeatedly reconsidering the
	// already-matched prefix, including observations sharing a timestamp.
	rollingAfterMS, rollingAfterID := lowerMS, ""
	// Empty queued ranges also cost a database lookup. Count each range
	// inspection against the budget so a large import cannot make one CLI
	// invocation run without bound when agent activity is sparse.
	for work := 0; work < limit; work++ {
		var rangeID, cursorID string
		var end, cursor int64
		e = tx.QueryRowContext(ctx, `SELECT id,end_ms,cursor_ms,cursor_id FROM time_ranges ORDER BY start_ms,id LIMIT 1`).Scan(&rangeID, &end, &cursor, &cursorID)
		if e != nil && e != sql.ErrNoRows {
			return TimeMatchResult{}, timeFailure()
		}
		var id string
		var stamp int64
		if e == nil {
			err := tx.QueryRowContext(ctx, `SELECT o.id,o.timestamp_ms FROM observations o INDEXED BY idx_observations_time JOIN sources s ON s.source_id=o.source_id AND s.harness NOT IN ('chatgpt','chatexport') WHERE o.timestamp_ms>=? AND o.timestamp_ms<? AND (o.timestamp_ms>? OR (o.timestamp_ms=? AND o.id>?)) ORDER BY o.timestamp_ms,o.id LIMIT 1`, cursor, end, cursor, cursor, cursorID).Scan(&id, &stamp)
			if err == sql.ErrNoRows {
				if _, err = tx.ExecContext(ctx, `DELETE FROM time_ranges WHERE id=?`, rangeID); err != nil {
					return TimeMatchResult{}, timeFailure()
				}
				continue
			}
			if err != nil {
				return TimeMatchResult{}, timeFailure()
			}
		} else {
			err := tx.QueryRowContext(ctx, `SELECT o.id,o.timestamp_ms FROM observations o INDEXED BY idx_observations_time JOIN sources s ON s.source_id=o.source_id AND s.harness NOT IN ('chatgpt','chatexport') WHERE (o.timestamp_ms,o.id)>(?,?) AND o.timestamp_ms<? AND NOT EXISTS(SELECT 1 FROM time_assignments a WHERE a.obs_id=o.id) ORDER BY o.timestamp_ms,o.id LIMIT 1`, rollingAfterMS, rollingAfterID, upperMS).Scan(&id, &stamp)
			if err == sql.ErrNoRows {
				break
			}
			if err != nil {
				return TimeMatchResult{}, timeFailure()
			}
		}
		if e = s.reconcileObservation(ctx, tx, id, stamp); e != nil {
			return TimeMatchResult{}, timeFailure()
		}
		if rangeID != "" {
			if _, e = tx.ExecContext(ctx, `UPDATE time_ranges SET cursor_ms=?,cursor_id=? WHERE id=?`, stamp, id, rangeID); e != nil {
				return TimeMatchResult{}, timeFailure()
			}
		} else {
			rollingAfterMS, rollingAfterID = stamp, id
		}
		out.Processed++
	}
	var ranges, rolling int64
	if e = tx.QueryRowContext(ctx, `SELECT count(*) FROM time_ranges`).Scan(&ranges); e != nil {
		return TimeMatchResult{}, timeFailure()
	}
	if e = tx.QueryRowContext(ctx, `SELECT count(*) FROM observations o INDEXED BY idx_observations_time JOIN sources s ON s.source_id=o.source_id AND s.harness NOT IN ('chatgpt','chatexport') WHERE o.timestamp_ms>=? AND o.timestamp_ms<? AND NOT EXISTS(SELECT 1 FROM time_assignments a WHERE a.obs_id=o.id)`, lowerMS, upperMS).Scan(&rolling); e != nil {
		return TimeMatchResult{}, timeFailure()
	}
	out.Remaining = ranges + rolling
	out.Partial = out.Remaining > 0
	if e = tx.Commit(); e != nil {
		return TimeMatchResult{}, timeFailure()
	}
	return out, nil
}

// DecideTime only accepts an extant observation and an existing keyed task.
// Unreject removes a veto; confirm replaces the previous confirmation in one transaction.
func (s *Store) DecideTime(ctx context.Context, observationID, taskID, action string) error {
	if !digest(observationID) || !digest(taskID) || !oneOf(action, "confirm", "reject", "unreject", "clear-rejection") {
		return errors.New("activitystore: invalid time decision")
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return timeFailure()
	}
	defer tx.Rollback()
	var stamp int64
	if e = tx.QueryRowContext(ctx, `SELECT timestamp_ms FROM observations WHERE id=?`, observationID).Scan(&stamp); e != nil {
		return errors.New("activitystore: unknown observation")
	}
	var previous sql.NullString
	if e = tx.QueryRowContext(ctx, `SELECT task_id FROM manual_decisions WHERE obs_id=? AND action='confirm'`, observationID).Scan(&previous); e != nil && e != sql.ErrNoRows {
		return timeFailure()
	}
	now := time.Now().UnixMilli()
	var exists int
	if e = tx.QueryRowContext(ctx, `SELECT 1 FROM time_entries t JOIN time_scopes s ON s.id=t.scope_id AND s.projection='mvp' WHERE t.task_id=? LIMIT 1`, taskID).Scan(&exists); e != nil {
		// An orphaned veto remains reversible after its time entry is removed.
		if action != "unreject" && action != "clear-rejection" {
			return errors.New("activitystore: unknown task")
		}
		if e = tx.QueryRowContext(ctx, `SELECT 1 FROM manual_decisions WHERE obs_id=? AND task_id=? AND action='reject'`, observationID, taskID).Scan(&exists); e != nil {
			return errors.New("activitystore: unknown rejection")
		}
	}
	switch action {
	case "confirm":
		if _, e = tx.ExecContext(ctx, `DELETE FROM manual_decisions WHERE obs_id=? AND action='confirm'`, observationID); e != nil {
			return timeFailure()
		}
		if _, e = tx.ExecContext(ctx, `DELETE FROM manual_decisions WHERE obs_id=? AND task_id=? AND action='reject'`, observationID, taskID); e != nil {
			return timeFailure()
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO manual_decisions(obs_id,task_id,action,updated_ms) VALUES(?,?,'confirm',?)`, observationID, taskID, now)
	case "reject":
		// A rejection of a confirmed task explicitly clears that confirmation.
		if _, e = tx.ExecContext(ctx, `DELETE FROM manual_decisions WHERE obs_id=? AND task_id=? AND action='confirm'`, observationID, taskID); e != nil {
			return timeFailure()
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO manual_decisions(obs_id,task_id,action,updated_ms) VALUES(?,?,'reject',?) ON CONFLICT(obs_id,task_id,action) DO UPDATE SET updated_ms=excluded.updated_ms`, observationID, taskID, now)
	default:
		_, e = tx.ExecContext(ctx, `DELETE FROM manual_decisions WHERE obs_id=? AND task_id=? AND action='reject'`, observationID, taskID)
	}
	if e != nil {
		return timeFailure()
	}
	if action == "clear-rejection" {
		action = "unreject"
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO time_decision_history(obs_id,previous_task_id,task_id,action,updated_ms) VALUES(?,?,?,?,?)`, observationID, previous, taskID, action, now); e != nil {
		return timeFailure()
	}
	if e = s.reconcileObservation(ctx, tx, observationID, stamp); e != nil {
		return timeFailure()
	}
	if e = tx.Commit(); e != nil {
		return timeFailure()
	}
	return nil
}
func (s *Store) ExplainTime(ctx context.Context, observationID string) (TimeExplanation, error) {
	out := TimeExplanation{ObservationID: observationID, Candidates: []TimeCandidate{}, DecisionHistory: []TimeDecisionHistory{}}
	if !digest(observationID) {
		return TimeExplanation{}, errors.New("activitystore: invalid observation handle")
	}
	tx, e := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		return TimeExplanation{}, timeFailure()
	}
	defer tx.Rollback()
	e = tx.QueryRowContext(ctx, `SELECT timestamp_ms,COALESCE((SELECT status FROM time_assignments WHERE obs_id=o.id),'pending'),COALESCE((SELECT task_id FROM time_assignments WHERE obs_id=o.id),'') FROM observations o WHERE id=?`, observationID).Scan(&out.TimestampMS, &out.Status, &out.TaskID)
	if e != nil {
		return TimeExplanation{}, errors.New("activitystore: unknown observation")
	}
	rows, e := tx.QueryContext(ctx, `SELECT task_id,method,confidence FROM time_candidates WHERE obs_id=? ORDER BY task_id`, observationID)
	if e != nil {
		return TimeExplanation{}, timeFailure()
	}
	defer rows.Close()
	for rows.Next() {
		var c TimeCandidate
		if e = rows.Scan(&c.TaskID, &c.Method, &c.Confidence); e != nil {
			return TimeExplanation{}, timeFailure()
		}
		out.Candidates = append(out.Candidates, c)
	}
	if rows.Err() != nil {
		return TimeExplanation{}, timeFailure()
	}
	if e = rows.Close(); e != nil {
		return TimeExplanation{}, timeFailure()
	}
	rows, e = tx.QueryContext(ctx, `SELECT previous_task_id,task_id,action,updated_ms FROM time_decision_history WHERE obs_id=? ORDER BY id DESC LIMIT 101`, observationID)
	if e != nil {
		return TimeExplanation{}, timeFailure()
	}
	defer rows.Close()
	for rows.Next() {
		var previous sql.NullString
		var h TimeDecisionHistory
		if e = rows.Scan(&previous, &h.TaskID, &h.Action, &h.UpdatedMS); e != nil {
			return TimeExplanation{}, timeFailure()
		}
		if len(out.DecisionHistory) == 100 {
			out.HistoryTruncated = true
			break
		}
		if previous.Valid {
			h.PreviousTaskID = previous.String
		}
		out.DecisionHistory = append(out.DecisionHistory, h)
	}
	if rows.Err() != nil {
		return TimeExplanation{}, timeFailure()
	}
	if e = rows.Close(); e != nil {
		return TimeExplanation{}, timeFailure()
	}
	if e = tx.Commit(); e != nil {
		return TimeExplanation{}, timeFailure()
	}
	return out, nil
}
func (s *Store) ListTimeDecisions(ctx context.Context, lowerMS, upperMS int64, limit int, afterMS int64, afterID string) (TimeDecisionPage, error) {
	if !validTimeWindow(lowerMS, upperMS) || limit < 1 || limit > 1000 || !(afterMS == -1 && afterID == "" || afterMS >= lowerMS && afterMS < upperMS && digest(afterID)) {
		return TimeDecisionPage{}, errors.New("activitystore: invalid time window, limit or cursor")
	}
	query := `SELECT o.id,o.timestamp_ms,COALESCE(a.status,'pending'),(SELECT count(*) FROM time_candidates c WHERE c.obs_id=o.id) FROM observations o INDEXED BY idx_observations_time JOIN sources s ON s.source_id=o.source_id AND s.harness NOT IN ('chatgpt','chatexport') LEFT JOIN time_assignments a ON a.obs_id=o.id WHERE o.timestamp_ms>=? AND o.timestamp_ms<?`
	var rows *sql.Rows
	var e error
	if afterMS == -1 {
		rows, e = s.db.QueryContext(ctx, query+` ORDER BY o.timestamp_ms,o.id LIMIT ?`, lowerMS, upperMS, limit+1)
	} else {
		rows, e = s.db.QueryContext(ctx, query+` AND (o.timestamp_ms>? OR (o.timestamp_ms=? AND o.id>?)) ORDER BY o.timestamp_ms,o.id LIMIT ?`, lowerMS, upperMS, afterMS, afterMS, afterID, limit+1)
	}
	if e != nil {
		return TimeDecisionPage{}, timeFailure()
	}
	defer rows.Close()
	out := TimeDecisionPage{Items: []TimeDecisionBrief{}}
	for rows.Next() {
		var b TimeDecisionBrief
		if e = rows.Scan(&b.ObservationID, &b.TimestampMS, &b.Status, &b.CandidateCount); e != nil {
			return TimeDecisionPage{}, timeFailure()
		}
		if len(out.Items) == limit {
			out.HasMore = true
			break
		}
		out.Items = append(out.Items, b)
	}
	if rows.Err() != nil {
		return TimeDecisionPage{}, timeFailure()
	}
	if out.HasMore {
		last := out.Items[len(out.Items)-1]
		out.NextAfterMS, out.NextAfterID = last.TimestampMS, last.ObservationID
	}
	return out, nil
}
func (s *Store) TimeReport(ctx context.Context, lowerMS, upperMS int64) (TimeReport, error) {
	out := TimeReport{Harnesses: []TimeHarnessReport{}, PerIssueTokenUsageAvailable: false}
	if !validTimeWindow(lowerMS, upperMS) {
		return out, errors.New("activitystore: invalid time window")
	}
	tx, e := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		return TimeReport{}, timeFailure()
	}
	defer tx.Rollback()
	// This legacy report owns only confirmed MVP observations. Check
	// catalog membership in the same snapshot, even during reimport before
	// reconciliation drains. Existence, not overlap, is the requirement.
	rows, e := tx.QueryContext(ctx, `
 SELECT s.harness,count(*)
 FROM observations o INDEXED BY idx_observations_time
 JOIN sources s ON s.source_id=o.source_id
 JOIN time_assignments a ON a.obs_id=o.id AND a.status='assigned'
 JOIN manual_decisions m ON m.obs_id=a.obs_id AND m.task_id=a.task_id AND m.action='confirm'
 WHERE o.timestamp_ms>=? AND o.timestamp_ms<?
 AND EXISTS (SELECT 1 FROM time_entries t JOIN time_scopes sc
 ON sc.id=t.scope_id AND sc.projection='mvp' WHERE t.task_id=a.task_id)
 GROUP BY s.harness ORDER BY s.harness`, lowerMS, upperMS)
	if e != nil {
		return TimeReport{}, timeFailure()
	}
	for rows.Next() {
		var h TimeHarnessReport
		if e = rows.Scan(&h.Harness, &h.Assigned); e != nil {
			break
		}
		h.Observations = h.Assigned
		out.Harnesses = append(out.Harnesses, h)
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return TimeReport{}, timeFailure()
	}
	// Interval intersection is human tracked time, not inferred agent effort.
	e = tx.QueryRowContext(ctx, `SELECT COALESCE(sum(min(t.end_ms,?)-max(t.start_ms,?)),0) FROM time_entries t JOIN time_scopes s ON s.id=t.scope_id AND s.projection='mvp' WHERE t.start_ms<? AND t.end_ms>?`, upperMS, lowerMS, upperMS, lowerMS).Scan(&out.HumanTimeMS)
	if e != nil {
		return TimeReport{}, timeFailure()
	}
	out.AIWork, e = s.taskWork(ctx, tx, lowerMS, upperMS, "")
	if e != nil {
		return TimeReport{}, e
	}
	out.PerIssueTokenUsageAvailable = out.AIWork != nil && out.AIWork.Total.TokenEvents > 0
	var queued int64
	if e = tx.QueryRowContext(ctx, `SELECT count(*) FROM time_ranges`).Scan(&queued); e != nil {
		return TimeReport{}, timeFailure()
	}
	out.PendingRanges = queued
	out.Partial = out.Partial || queued > 0
	if e = tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(CASE WHEN last_import_complete=0 THEN 1 ELSE 0 END),0) FROM time_scopes WHERE projection='mvp'`).Scan(&out.ScopeCount, &out.IncompleteScopeCount); e != nil {
		return TimeReport{}, timeFailure()
	}
	out.Partial = out.Partial || out.IncompleteScopeCount > 0
	summary, e := summaryInTx(ctx, tx)
	if e != nil {
		return TimeReport{}, timeFailure()
	}
	out.SourceOutcomes = summary.Outcomes
	out.SourceUnavailable = summary.Unavailable
	out.Partial = out.Partial || summary.Partial || summary.Unavailable
	if e = tx.Commit(); e != nil {
		return TimeReport{}, timeFailure()
	}
	return out, nil
}
