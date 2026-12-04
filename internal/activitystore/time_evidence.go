//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
)

const sourceEvidenceHorizonMS int64 = 4 * 60 * 60 * 1000

// validEvidenceRepository accepts only a repository coordinate, never a URL,
// path, credential, branch, or unverified imported task identity.
func validEvidenceRepository(repo string) bool {
	parts := strings.Split(repo, "/")
	if len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || len(part) > 100 {
			return false
		}
		for _, ch := range part {
			if ch < '0' || ch > '9' {
				if ch < 'A' || ch > 'Z' {
					if ch < 'a' || ch > 'z' {
						if ch != '.' && ch != '-' && ch != '_' {
							return false
						}
					}
				}
			}
		}
	}
	return true
}

func validIssueNumber(number string) bool {
	parsed, err := strconv.ParseInt(number, 10, 64)
	return err == nil && parsed > 0 && strconv.FormatInt(parsed, 10) == number
}

// UpsertTimeSourceEvidence only records keyed context from an already-known
// Codex source/session, provided its published cursor still matches the
// caller's verified cursor. The first-line repository and branch are not stored.
// A four-hour horizon avoids applying a session's initial branch to later
// work in a multi-day session. Any changed context queues bounded re-evaluation.
func (s *Store) UpsertTimeSourceEvidence(ctx context.Context, sourceID, sessionID string, expected *CursorState, anchorMS int64, repo, branchIssue string) error {
	if !digest(sourceID) || !digest(sessionID) || anchorMS < 0 || anchorMS > math.MaxInt64-sourceEvidenceHorizonMS ||
		(repo != "" && !validEvidenceRepository(repo)) || branchIssue != "" && (repo == "" || !validIssueNumber(branchIssue)) {
		return errors.New("activitystore: invalid structured time evidence")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return timeFailure()
	}
	defer tx.Rollback()
	var live CursorState
	var harness, sourceType string
	err = tx.QueryRowContext(ctx, `SELECT s.generation,s.offset,s.fingerprint,s.status,s.source_size,s.source_identity,s.harness,s.type FROM sources s JOIN source_sessions ss ON ss.source_id=s.source_id WHERE s.source_id=? AND ss.session_id=?`, sourceID, sessionID).Scan(&live.Generation, &live.Offset, &live.Fingerprint, &live.Status, &live.SourceSize, &live.SourceIdentity, &harness, &sourceType)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		return timeFailure()
	}
	if expected == nil || live != *expected || harness != "codex" || sourceType != "jsonl" || live.Generation <= 0 || live.Status != "complete" {
		return ErrConflict
	}
	generation := live.Generation
	repoID := ""
	if repo != "" {
		repo = strings.ToLower(repo)
		repoID = s.ScopedID("time-repo", repo)
	}
	issueID := ""
	if branchIssue != "" {
		issueID = s.ScopedID("time-issue", repo, branchIssue)
	}
	var oldGeneration, oldAnchor int64
	var oldRepo, oldIssue string
	err = tx.QueryRowContext(ctx, `SELECT generation,anchor_ms,repo_id,branch_issue_id FROM time_source_evidence WHERE source_id=? AND session_id=?`, sourceID, sessionID).Scan(&oldGeneration, &oldAnchor, &oldRepo, &oldIssue)
	if err != nil && err != sql.ErrNoRows {
		return timeFailure()
	}
	if err == nil && oldGeneration == generation && oldAnchor == anchorMS && oldRepo == repoID && oldIssue == issueID {
		return tx.Commit()
	}
	hadOldEvidence := err == nil
	if _, err = tx.ExecContext(ctx, `INSERT INTO time_source_evidence(source_id,session_id,generation,anchor_ms,repo_id,branch_issue_id) VALUES(?,?,?,?,?,?) ON CONFLICT(source_id,session_id) DO UPDATE SET generation=excluded.generation,anchor_ms=excluded.anchor_ms,repo_id=excluded.repo_id,branch_issue_id=excluded.branch_issue_id`, sourceID, sessionID, generation, anchorMS, repoID, issueID); err != nil {
		return timeFailure()
	}
	queueHorizon := func(anchor int64) error {
		// Invalidate derived results in the same transaction as the evidence
		// change. Otherwise ExplainTime can show stale medium candidates until
		// the queued retrospective batch reaches this session.
		for _, table := range []string{"time_candidates", "time_assignments"} {
			_, e := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE obs_id IN (SELECT id FROM observations WHERE source_id=? AND session_id=? AND timestamp_ms>=? AND timestamp_ms<?)`, sourceID, sessionID, anchor, anchor+sourceEvidenceHorizonMS)
			if e != nil {
				return e
			}
		}
		var first, last sql.NullInt64
		if e := tx.QueryRowContext(ctx, `SELECT min(timestamp_ms),max(timestamp_ms) FROM observations WHERE source_id=? AND session_id=? AND timestamp_ms>=? AND timestamp_ms<?`, sourceID, sessionID, anchor, anchor+sourceEvidenceHorizonMS).Scan(&first, &last); e != nil {
			return e
		}
		if first.Valid {
			end := last.Int64 + 1
			id := s.ScopedID("time-range", strconv.FormatInt(first.Int64, 10), strconv.FormatInt(end, 10))
			_, e := tx.ExecContext(ctx, `INSERT INTO time_ranges(id,start_ms,end_ms,cursor_ms,cursor_id) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET cursor_ms=excluded.cursor_ms,cursor_id=excluded.cursor_id`, id, first.Int64, end, first.Int64, "")
			return e
		}
		return nil
	}
	if hadOldEvidence && oldAnchor != anchorMS {
		if err = queueHorizon(oldAnchor); err != nil {
			return timeFailure()
		}
	}
	if err = queueHorizon(anchorMS); err != nil {
		return timeFailure()
	}
	if err = tx.Commit(); err != nil {
		return timeFailure()
	}
	return nil
}

// TimeSourceEvidenceNeeded selects only collected Codex sources with relevant
// observations. A current-generation result is not read from logs again.
func (s *Store) TimeSourceEvidenceNeeded(ctx context.Context, sourceID string, lowerMS, upperMS int64) (bool, error) {
	if !digest(sourceID) || !validTimeWindow(lowerMS, upperMS) {
		return false, errors.New("activitystore: invalid enrichment window")
	}
	var needed int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sources s JOIN observations o ON o.source_id=s.source_id WHERE s.source_id=? AND s.harness='codex' AND o.timestamp_ms>=? AND o.timestamp_ms<? AND NOT EXISTS(SELECT 1 FROM time_source_evidence e WHERE e.source_id=s.source_id AND e.generation=s.generation))`, sourceID, lowerMS, upperMS).Scan(&needed)
	if err != nil {
		return false, timeFailure()
	}
	return needed != 0, nil
}

func (s *Store) timeSourceEvidence(ctx context.Context, tx *sql.Tx, observationID string, stamp int64) (string, string, error) {
	var repoID, issueID string
	err := tx.QueryRowContext(ctx, `SELECT e.repo_id,e.branch_issue_id FROM observations o JOIN time_source_evidence e ON e.source_id=o.source_id AND e.session_id=o.session_id JOIN sources s ON s.source_id=e.source_id AND s.generation=e.generation WHERE o.id=? AND e.anchor_ms<=? AND e.anchor_ms>?`, observationID, stamp, stamp-sourceEvidenceHorizonMS).Scan(&repoID, &issueID)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return repoID, issueID, nil
}

// A task's branch-comparable issue key requires a canonical GitHub issue URL
// and an independently validated matching repository coordinate.
func (s *Store) timeTaskIssueKey(v TimeEntryInput) string {
	if v.TaskKind != "github_issue" || !validEvidenceRepository(v.Repository) {
		return ""
	}
	u, err := url.Parse(v.TaskURL)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "issues" || !validEvidenceRepository(parts[0]+"/"+parts[1]) || !strings.EqualFold(parts[0]+"/"+parts[1], v.Repository) || !validIssueNumber(parts[3]) {
		return ""
	}
	return s.ScopedID("time-issue", strings.ToLower(v.Repository), parts[3])
}

// Only entries overlapping this observation may provide metadata. Conflicting
// overlapping keys are unknown rather than a reason to elevate or exclude.
func (s *Store) timeTaskEvidence(ctx context.Context, tx *sql.Tx, taskID string, stamp int64) (string, string, error) {
	var minRepo, maxRepo, minIssue, maxIssue string
	err := tx.QueryRowContext(ctx, `SELECT min(t.repo_id),max(t.repo_id),min(t.issue_id),max(t.issue_id) FROM time_entries t JOIN time_scopes s ON s.id=t.scope_id AND s.projection='mvp' WHERE t.task_id=? AND t.start_ms<=? AND t.end_ms>?`, taskID, stamp, stamp).Scan(&minRepo, &maxRepo, &minIssue, &maxIssue)
	if err != nil {
		return "", "", err
	}
	if minRepo != maxRepo || minIssue != maxIssue {
		return "", "", nil
	}
	return minRepo, minIssue, nil
}
