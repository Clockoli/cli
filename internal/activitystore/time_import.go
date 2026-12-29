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
	"time"
	"unicode"
)

// TimeEntryInput contains source identities only in memory. No raw identity or
// source path is written to the private activity database.
type TimeEntryInput struct {
	RecordID, TaskKind, TaskID, TaskURL, Repository, UpdatedAt string
	StartMS, EndMS                                             int64
}
type TimeImportResult struct {
	Added    int64 `json:"added"`
	Changed  int64 `json:"changed"`
	Deleted  int64 `json:"deleted"`
	Revision int64 `json:"revision"`
	Complete bool  `json:"complete"`
}

func validTimeIdentity(v string) bool {
	if v == "" || len(v) > 8192 || strings.TrimSpace(v) != v {
		return false
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
func validTimeURL(v string) bool {
	if !validTimeIdentity(v) {
		return false
	}
	u, err := url.Parse(v)
	if err != nil || u.User != nil || u.Fragment != "" && u.Scheme == "" {
		return false
	}
	if (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" {
		return true
	}
	// The v1 repository also supports unresolved imported owner/project/slug.
	if u.Scheme != "" || u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	parts := strings.Split(v, "/")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return false
		}
		for _, r := range p {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' {
				return false
			}
		}
	}
	return true
}
func validTimeEntry(v TimeEntryInput) bool {
	if !validTimeIdentity(v.RecordID) || !validTimeIdentity(v.TaskKind) || !validTimeIdentity(v.TaskID) || !validTimeURL(v.TaskURL) || (v.Repository != "" && !validTimeIdentity(v.Repository)) {
		return false
	}
	if v.StartMS < 0 || v.EndMS < v.StartMS {
		return false
	}
	parsed, e := time.Parse(time.RFC3339Nano, v.UpdatedAt)
	return e == nil && parsed.Location() != nil && parsed.UnixMilli() >= 0
}

// ImportTime atomically reconciles one immutable destination/actor scope. Only
// complete snapshots may remove records; partial snapshots are upsert-only.
// No collection evidence, usage counter, or manual decision is touched.
func (s *Store) ImportTime(ctx context.Context, destination, actorKind, actorID string, entries []TimeEntryInput, complete bool) (TimeImportResult, error) {
	var result TimeImportResult
	if !validTimeIdentity(destination) || !validTimeIdentity(actorKind) || !validTimeIdentity(actorID) {
		return result, errors.New("activitystore: invalid time scope")
	}
	scope := s.ScopedID("time-scope", destination, actorKind, actorID)
	type normalized struct {
		id, task, repo, issue, source string
		start, end                    int64
	}
	items := make([]normalized, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, v := range entries {
		if !validTimeEntry(v) {
			return result, errors.New("activitystore: invalid time entry")
		}
		id := s.ScopedID("time-record", scope, v.RecordID)
		if seen[id] {
			return result, errors.New("activitystore: duplicate time record")
		}
		seen[id] = true
		repo := ""
		if v.Repository != "" {
			coordinate := v.Repository
			if validEvidenceRepository(coordinate) {
				coordinate = strings.ToLower(coordinate)
			}
			repo = s.ScopedID("time-repo", coordinate)
		}
		items = append(items, normalized{id: id, task: s.ScopedID("time-task", destination, v.TaskKind, v.TaskID), repo: repo, issue: s.timeTaskIssueKey(v), source: s.ScopedID("time-revision", v.UpdatedAt, v.TaskKind, v.TaskID, v.TaskURL, v.Repository, strconv.FormatInt(v.StartMS, 10), strconv.FormatInt(v.EndMS, 10)), start: v.StartMS, end: v.EndMS})
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, errors.New("activitystore: time import failed")
	}
	defer tx.Rollback()
	var revision int64
	err = tx.QueryRowContext(ctx, `SELECT revision FROM time_scopes WHERE id=?`, scope).Scan(&revision)
	if err != nil && err != sql.ErrNoRows {
		return result, errors.New("activitystore: time import failed")
	}
	if revision == math.MaxInt64 {
		return result, errors.New("activitystore: time revision exhausted")
	}
	next := revision + 1
	// INSERT OR IGNORE and the scoped revision update are serialized by SQLite's
	// write transaction. A failed later queue write rolls back both.
	if _, err = tx.ExecContext(ctx, `INSERT INTO time_scopes(id,revision) VALUES(?,0) ON CONFLICT(id) DO NOTHING`, scope); err != nil {
		return result, errors.New("activitystore: time import failed")
	}
	enqueue := func(start, end int64) error {
		if start == end {
			return nil // A zero-length completion contains no observation.
		}
		id := s.ScopedID("time-range", strconv.FormatInt(start, 10), strconv.FormatInt(end, 10))
		_, e := tx.ExecContext(ctx, `INSERT INTO time_ranges(id,start_ms,end_ms,cursor_ms,cursor_id) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET cursor_ms=excluded.cursor_ms,cursor_id=excluded.cursor_id`, id, start, end, start, "")
		return e
	}
	for _, v := range items {
		var oldScope, oldTask, oldRepo, oldIssue, oldSource string
		var start, end int64
		e := tx.QueryRowContext(ctx, `SELECT scope_id,task_id,repo_id,issue_id,source_revision,start_ms,end_ms FROM time_entries WHERE id=?`, v.id).Scan(&oldScope, &oldTask, &oldRepo, &oldIssue, &oldSource, &start, &end)
		if e != nil && e != sql.ErrNoRows {
			return result, errors.New("activitystore: time import failed")
		}
		if e == nil && oldScope != scope {
			return result, errors.New("activitystore: time identity conflict")
		}
		changed := e == sql.ErrNoRows || oldTask != v.task || oldRepo != v.repo || oldIssue != v.issue || oldSource != v.source || start != v.start || end != v.end
		if e == sql.ErrNoRows {
			result.Added++
		} else if changed {
			result.Changed++
			if err = enqueue(start, end); err != nil {
				return TimeImportResult{}, errors.New("activitystore: time import failed")
			}
		}
		if changed {
			if err = enqueue(v.start, v.end); err != nil {
				return TimeImportResult{}, errors.New("activitystore: time import failed")
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO time_entries(id,scope_id,task_id,repo_id,issue_id,start_ms,end_ms,source_revision,seen_revision) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET task_id=excluded.task_id,repo_id=excluded.repo_id,issue_id=excluded.issue_id,start_ms=excluded.start_ms,end_ms=excluded.end_ms,source_revision=excluded.source_revision,seen_revision=excluded.seen_revision`, v.id, scope, v.task, v.repo, v.issue, v.start, v.end, v.source, next); err != nil {
			return TimeImportResult{}, errors.New("activitystore: time import failed")
		}
	}
	if complete {
		rows, e := tx.QueryContext(ctx, `SELECT start_ms,end_ms FROM time_entries WHERE scope_id=? AND seen_revision<>?`, scope, next)
		if e != nil {
			return TimeImportResult{}, errors.New("activitystore: time import failed")
		}
		var obsolete [][2]int64
		for rows.Next() {
			var start, end int64
			if e = rows.Scan(&start, &end); e != nil {
				break
			}
			obsolete = append(obsolete, [2]int64{start, end})
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return TimeImportResult{}, errors.New("activitystore: time import failed")
		}
		for _, interval := range obsolete {
			if err = enqueue(interval[0], interval[1]); err != nil {
				return TimeImportResult{}, errors.New("activitystore: time import failed")
			}
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM time_entries WHERE scope_id=? AND seen_revision<>?`, scope, next); err != nil {
			return TimeImportResult{}, errors.New("activitystore: time import failed")
		}
		result.Deleted = int64(len(obsolete))
	}
	result.Revision = revision
	result.Complete = complete
	completeFlag := int64(0)
	if complete {
		completeFlag = 1
	}
	if result.Added+result.Changed+result.Deleted == 0 && revision > 0 {
		// Replays retain the data revision but record the last import's
		// completeness. Seen markers in this transaction are only provisional.
		if _, err = tx.ExecContext(ctx, `UPDATE time_entries SET seen_revision=? WHERE scope_id=? AND seen_revision=?`, revision, scope, next); err != nil {
			return TimeImportResult{}, errors.New("activitystore: time import failed")
		}
		if _, err = tx.ExecContext(ctx, `UPDATE time_scopes SET last_import_complete=?,last_complete_revision=CASE WHEN ?=1 THEN revision ELSE last_complete_revision END WHERE id=?`, completeFlag, completeFlag, scope); err != nil {
			return TimeImportResult{}, errors.New("activitystore: time import failed")
		}
		if err = tx.Commit(); err != nil {
			return TimeImportResult{}, errors.New("activitystore: time import failed")
		}
		return result, nil
	}
	if result.Added+result.Changed+result.Deleted == 0 && !complete {
		return result, nil // Empty partial input cannot create a scoped snapshot.
	}
	if _, err = tx.ExecContext(ctx, `UPDATE time_scopes SET revision=?,last_complete_revision=CASE WHEN ?=1 THEN ? ELSE last_complete_revision END,last_import_complete=? WHERE id=? AND revision=?`, next, completeFlag, next, completeFlag, scope, revision); err != nil {
		return TimeImportResult{}, errors.New("activitystore: time import failed")
	}
	if err = tx.Commit(); err != nil {
		return TimeImportResult{}, errors.New("activitystore: time import failed")
	}
	result.Revision = next
	return result, nil
}
