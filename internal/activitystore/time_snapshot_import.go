//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/clockolitime"
)

// TimeImportScope is supplied by a trusted caller for one explicit destination
// and actor. CompleteIndexValidated is an assertion by that caller that a
// trustworthy complete task index was checked against every completed record
// and that the directory was not a filtered copy. The parser's Complete marker
// alone does NOT establish either property. Never set it from that marker.
type TimeImportScope struct {
	Destination            string
	StorageLogin           string
	ActorKind              string
	ActorID                string
	CompleteIndexValidated bool
}

// TimeInvalidation is a durable half-open UTC range. ID is a queue cursor, not
// an imported identity; ScopeID is keyed and cannot reveal the destination.
type TimeInvalidation struct {
	ID             int64
	ScopeID        string
	StartMS, EndMS int64
}

// Membership only. Human time and temporal relevance always read completed
// entries directly. Do not give provisional identities synthetic intervals.
const authorizedTaskIDs = `(SELECT scope_id,task_id FROM time_entries UNION ALL
 SELECT id,pinned_task FROM time_scopes WHERE pinned_task IS NOT NULL AND projection='phase4a' AND last_completeness='complete')`

type keyedTimeEntry struct {
	id, task, kind, url, repo, issue, issueKind string
	start, end                                  int64
}

var timeRecordID = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)
var timeLogin = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
var issuePath = regexp.MustCompile(`^/([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9][A-Za-z0-9._-]{0,99})/(issues|pull)/([1-9][0-9]*)/?$`)

func safeImportField(v string, max int) bool {
	if len(v) == 0 || len(v) > max || !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}
func validImportURL(raw string) bool {
	return raw == "" || safeImportField(raw, 2048) && clockolitime.ValidTaskIdentity(raw)
}
func (s *Store) keyedEntry(scope string, r clockolitime.Record) keyedTimeEntry {
	v := keyedTimeEntry{id: s.ScopedID("clockoli-time-record", scope, r.ID), task: s.ScopedID("clockoli-time-task", scope, r.TaskKind, r.TaskID), kind: s.ScopedID("clockoli-time-task-kind", r.TaskKind), start: r.StartUTC.UnixMilli(), end: r.EndUTC.UnixMilli()}
	alias := r.URL
	if alias == "" && strings.HasPrefix(r.TaskID, "url:") {
		alias = strings.TrimPrefix(r.TaskID, "url:")
	}
	if alias != "" {
		v.url = s.ScopedID("clockoli-time-url", scope, alias)
		u, _ := url.Parse(alias)
		if u.Scheme == "https" && strings.EqualFold(u.Hostname(), "github.com") && u.Port() == "" {
			if p := issuePath.FindStringSubmatch(u.EscapedPath()); p != nil {
				owner, repo := strings.ToLower(p[1]), strings.ToLower(p[2])
				v.repo = s.ScopedID("clockoli-time-repo", owner, repo)
				v.issueKind = p[3]
				v.issue = s.ScopedID("clockoli-time-issue", owner, repo, p[3], p[4])
			}
		}
	}
	return v
}
func validImportRecord(r clockolitime.Record, scope TimeImportScope) bool {
	_, startOffset := r.StartUTC.Zone()
	_, endOffset := r.EndUTC.Zone()
	if startOffset != 0 || endOffset != 0 {
		return false
	}
	if !timeRecordID.MatchString(r.ID) || r.ActorKind != scope.ActorKind || r.ActorID != scope.ActorID || !safeImportField(r.TaskKind, 96) || !safeImportField(r.TaskID, 2048) || !validImportURL(r.URL) || !utf8.ValidString(r.Title) || len([]rune(r.Title)) > 300 || r.StartUTC.IsZero() || r.EndUTC.IsZero() || r.StartUTC.Location().String() != "UTC" || r.EndUTC.Location().String() != "UTC" || r.StartUTC.Nanosecond()%1e6 != 0 || r.EndUTC.Nanosecond()%1e6 != 0 || r.EndUTC.Before(r.StartUTC) || r.StartUTC.Year() < 1970 || r.EndUTC.Year() > 9999 || r.StartUTC.UnixMilli() < 0 || r.EndUTC.UnixMilli() > 253402300799999 {
		return false
	}
	if strings.HasPrefix(r.TaskID, "url:") && (len(r.TaskID) == len("url:") || !validImportURL(strings.TrimPrefix(r.TaskID, "url:"))) {
		return false
	}
	if strings.HasPrefix(r.TaskID, "url:") && r.URL != "" && strings.TrimPrefix(r.TaskID, "url:") != r.URL {
		return false
	}
	return true
}
func (a keyedTimeEntry) equal(b keyedTimeEntry) bool { return a == b }

// ImportClockoliSnapshot changes time evidence and its retrospective queue in
// one transaction. Partial snapshots never delete absent records. Idempotent
// replays keep the data revision and queue unchanged; completeness is tracked
// separately. Manual attribution overrides are keyed by stable activity and are
// intentionally untouched, including on deletion or changed task identity.
func (s *Store) ImportClockoliSnapshot(ctx context.Context, scope TimeImportScope, snapshot clockolitime.AttributionSnapshot) error {
	if !safeImportField(scope.Destination, 2048) || !timeLogin.MatchString(scope.StorageLogin) || !safeImportField(scope.ActorKind, 96) || !safeImportField(scope.ActorID, 256) || (snapshot.Completeness != clockolitime.Partial && snapshot.Completeness != clockolitime.Complete) || (snapshot.Completeness == clockolitime.Complete && !scope.CompleteIndexValidated) {
		return errors.New("activitystore: unverified time import scope")
	}
	scopeID := s.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	incoming := make(map[string]keyedTimeEntry, len(snapshot.Records))
	for _, r := range snapshot.Records {
		if !validImportRecord(r, scope) {
			return errors.New("activitystore: invalid time record")
		}
		v := s.keyedEntry(scopeID, r)
		if _, exists := incoming[v.id]; exists {
			return errors.New("activitystore: duplicate time record")
		}
		incoming[v.id] = v
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: time import begin failed")
	}
	defer tx.Rollback()
	var rev, completeRev int64
	var last, previousPin, pin string
	if task := snapshot.PinnedTask(); task != nil {
		if task.ActorID != scope.ActorID || task.ActorKind != scope.ActorKind || !validImportURL(task.URL) || task.URL == "" || task.TaskID != "url:"+task.URL || snapshot.Completeness != clockolitime.Complete {
			return errors.New("activitystore: invalid pinned identity")
		}
		pin = s.ScopedID("clockoli-time-task", scopeID, task.TaskKind, task.TaskID)
	}
	err = tx.QueryRowContext(ctx, `SELECT revision,last_complete_revision,last_completeness,coalesce(pinned_task,'') FROM time_scopes WHERE id=?`, scopeID).Scan(&rev, &completeRev, &last, &previousPin)
	if errors.Is(err, sql.ErrNoRows) {
		rev = 0
		completeRev = 0
		last = ""
	} else if err != nil {
		return errors.New("activitystore: time scope read failed")
	}
	previous := map[string]keyedTimeEntry{}
	rows, err := tx.QueryContext(ctx, `SELECT id,task_id,task_kind_id,url_id,repo_id,issue_id,issue_kind,start_ms,end_ms FROM time_entries WHERE scope_id=?`, scopeID)
	if err != nil {
		return errors.New("activitystore: time records read failed")
	}
	for rows.Next() {
		var v keyedTimeEntry
		if err = rows.Scan(&v.id, &v.task, &v.kind, &v.url, &v.repo, &v.issue, &v.issueKind, &v.start, &v.end); err != nil {
			break
		}
		previous[v.id] = v
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return errors.New("activitystore: time records read failed")
	}
	changed := pin != previousPin
	for id, v := range incoming {
		if old, ok := previous[id]; !ok || !old.equal(v) {
			changed = true
			break
		}
	}
	if snapshot.Completeness == clockolitime.Complete {
		for id := range previous {
			if _, ok := incoming[id]; !ok {
				changed = true
				break
			}
		}
	}
	next := rev
	if changed {
		next++
	}
	if last == "" {
		if snapshot.Completeness == clockolitime.Complete {
			completeRev = next
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO time_scopes(id,revision,last_complete_revision,last_completeness,projection) VALUES(?,?,?,?,'phase4a')`, scopeID, next, completeRev, snapshot.Completeness)
	} else {
		if snapshot.Completeness == clockolitime.Complete {
			completeRev = next
		}
		_, err = tx.ExecContext(ctx, `UPDATE time_scopes SET revision=?,last_complete_revision=?,last_completeness=?,projection='phase4a' WHERE id=?`, next, completeRev, snapshot.Completeness, scopeID)
	}
	if err != nil {
		return errors.New("activitystore: time scope write failed")
	}
	if pin != previousPin {
		if _, err = tx.ExecContext(ctx, "UPDATE time_scopes SET pinned_task=NULLIF(?,'') WHERE id=?", pin, scopeID); err != nil {
			return err
		}
	}
	// Deterministic ID order makes queue cursors stable across unordered snapshots.
	ids := make([]string, 0, len(incoming))
	for id := range incoming {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	queue := func(v keyedTimeEntry) error {
		if v.end == v.start {
			return nil
		}
		_, e := tx.ExecContext(ctx, `INSERT INTO time_invalidations(scope_id,start_ms,end_ms) VALUES(?,?,?)`, scopeID, v.start, v.end)
		return e
	}
	for _, id := range ids {
		v := incoming[id]
		old, exists := previous[id]
		if exists && old.equal(v) {
			if changed {
				if _, err = tx.ExecContext(ctx, `UPDATE time_entries SET seen_revision=? WHERE scope_id=? AND id=?`, next, scopeID, id); err != nil {
					return errors.New("activitystore: time record write failed")
				}
			}
			continue
		}
		if exists {
			if err = invalidateTimeSegments(ctx, tx, old); err != nil {
				return err
			}
			if queue(old) != nil {
				return errors.New("activitystore: time invalidation failed")
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO time_entries(id,scope_id,task_id,task_kind_id,url_id,repo_id,issue_id,issue_kind,start_ms,end_ms,source_revision,seen_revision) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET task_id=excluded.task_id,task_kind_id=excluded.task_kind_id,url_id=excluded.url_id,repo_id=excluded.repo_id,issue_id=excluded.issue_id,issue_kind=excluded.issue_kind,start_ms=excluded.start_ms,end_ms=excluded.end_ms,source_revision=excluded.source_revision,seen_revision=excluded.seen_revision WHERE time_entries.scope_id=excluded.scope_id`, v.id, scopeID, v.task, v.kind, v.url, v.repo, v.issue, v.issueKind, v.start, v.end, s.ScopedID("clockoli-time-revision", v.task, v.kind, v.url, v.repo, v.issue, v.issueKind, strconv.FormatInt(v.start, 10), strconv.FormatInt(v.end, 10)), next); err != nil {
			return errors.New("activitystore: time record write failed")
		}
		if queue(v) != nil {
			return errors.New("activitystore: time invalidation failed")
		}
	}
	if snapshot.Completeness == clockolitime.Complete {
		missing := make([]string, 0)
		for id := range previous {
			if _, ok := incoming[id]; !ok {
				missing = append(missing, id)
			}
		}
		sort.Strings(missing)
		for _, id := range missing {
			if err = invalidateTimeSegments(ctx, tx, previous[id]); err != nil {
				return err
			}
			if queue(previous[id]) != nil {
				return errors.New("activitystore: time invalidation failed")
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM time_entries WHERE scope_id=? AND id=?`, scopeID, id); err != nil {
				return errors.New("activitystore: time deletion failed")
			}
		}
	}
	// The scope revision also advances for unrelated timer records. Carry
	// only complete, still-authorized model or explicit decisions. The current task
	// revision and source proof remain mandatory at read and publish time.
	if changed && snapshot.Completeness == clockolitime.Complete && last == "complete" {
		_, err = tx.ExecContext(ctx, `UPDATE reconciliation_decisions AS d SET scope_revision=?1
        WHERE d.scope_id=?2 AND d.scope_revision=?3 AND d.prompt_version='python-port-batch-v4'
        AND (d.invocation_id IS NOT NULL OR (d.category='explicit' AND d.outcome='linked'))
        AND EXISTS(SELECT 1 FROM `+authorizedTaskIDs+` t JOIN attribution_tasks a ON a.id=t.task_id
        WHERE t.scope_id=?2 AND t.task_id=d.task_id AND a.revision=d.task_revision)
        AND EXISTS (SELECT 1 FROM reconciliation_publications p WHERE p.scope_id=d.scope_id AND p.evidence_id=d.evidence_id AND p.source_id=d.source_id AND p.context_id=d.context_id AND p.candidate_set_id=d.candidate_set_id AND p.retired=0)`, next, scopeID, rev)
		if err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: time import commit failed")
	}
	return nil
}

func invalidateTimeSegments(ctx context.Context, tx *sql.Tx, old keyedTimeEntry) error {
	// Invalidate assignments justified by this native record before its edit
	// or deletion. Retain the separate imported task identity and manual choices.
	if _, err := tx.ExecContext(ctx, `DELETE FROM attribution_segments WHERE task_id=? AND start_ms<? AND end_ms>?`, old.task, old.end, old.start); err != nil {
		return errors.New("activitystore: time segment invalidation failed")
	}
	return nil
}

func (s *Store) ListTimeInvalidations(ctx context.Context, n int) ([]TimeInvalidation, error) {
	if !limit(n) {
		return nil, errors.New("activitystore: invalid queue limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,scope_id,start_ms,end_ms FROM time_invalidations ORDER BY id LIMIT ?`, n)
	if err != nil {
		return nil, errors.New("activitystore: queue read failed")
	}
	defer rows.Close()
	result := []TimeInvalidation{}
	for rows.Next() {
		var v TimeInvalidation
		if err = rows.Scan(&v.ID, &v.ScopeID, &v.StartMS, &v.EndMS); err != nil || !digest(v.ScopeID) || v.EndMS <= v.StartMS {
			return nil, errors.New("activitystore: invalid queue row")
		}
		result = append(result, v)
	}
	if rows.Err() != nil {
		return nil, errors.New("activitystore: queue read failed")
	}
	return result, nil
}
func (s *Store) AckTimeInvalidations(ctx context.Context, ids []int64) error {
	if len(ids) == 0 || len(ids) > 100 {
		return errors.New("activitystore: invalid queue acknowledgement")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: queue begin failed")
	}
	defer tx.Rollback()
	seen := map[int64]bool{}
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return errors.New("activitystore: invalid queue acknowledgement")
		}
		seen[id] = true
		r, e := tx.ExecContext(ctx, `DELETE FROM time_invalidations WHERE id=?`, id)
		if e != nil {
			return errors.New("activitystore: queue acknowledgement failed")
		}
		n, e := r.RowsAffected()
		if e != nil || n != 1 {
			return ErrConflict
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: queue commit failed")
	}
	return nil
}
