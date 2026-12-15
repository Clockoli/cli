//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func importScope() TimeImportScope {
	return TimeImportScope{Destination: "local:fixture", StorageLogin: "alice", ActorKind: "human", ActorID: "github:123", CompleteIndexValidated: true}
}
func importRecord(id, task string, start, end int64) clockolitime.Record {
	return clockolitime.Record{ID: id, ActorKind: "human", ActorID: "github:123", TaskKind: "github_issue", TaskID: "url:" + task, URL: task, Title: "Ignored title", StartUTC: time.UnixMilli(start).UTC(), EndUTC: time.UnixMilli(end).UTC()}
}
func importSnapshot(kind clockolitime.Completeness, records ...clockolitime.Record) clockolitime.AttributionSnapshot {
	return clockolitime.AttributionSnapshot{Completeness: kind, Records: records}
}
func importState(t *testing.T, s *Store) (int64, string, int, int) {
	t.Helper()
	var rev int64
	var completeness string
	var entries, queue int
	scope := importScope()
	key := s.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	if err := s.db.QueryRow(`SELECT revision,last_completeness FROM time_scopes WHERE id=?`, key).Scan(&rev, &completeness); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM time_entries WHERE scope_id=?`, key).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM time_invalidations WHERE scope_id=?`, key).Scan(&queue); err != nil {
		t.Fatal(err)
	}
	return rev, completeness, entries, queue
}
func TestScopedTimeImportEditDeletionReplayAndRestart(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	scope := importScope()
	a := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 1000, 2000)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, a)); err != nil {
		t.Fatal(err)
	}
	if rev, com, n, q := importState(t, s); rev != 1 || com != "complete" || n != 1 || q != 1 {
		t.Fatalf("initial %d %s %d %d", rev, com, n, q)
	}
	var key, task, url string
	var from, to int64
	if err := s.db.QueryRow(`SELECT id,task_id,url_id,start_ms,end_ms FROM time_entries`).Scan(&key, &task, &url, &from, &to); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{key, task, url} {
		if len(v) != 64 || strings.Contains(v, "https") {
			t.Fatalf("unkeyed identity: %q", v)
		}
	}
	if from != 1000 || to != 2000 {
		t.Fatal(from, to)
	}
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, a)); err != nil {
		t.Fatal(err)
	}
	if rev, _, _, q := importState(t, s); rev != 1 || q != 1 {
		t.Fatalf("replay: %d %d", rev, q)
	}
	b := a
	b.StartUTC = time.UnixMilli(3000).UTC()
	b.EndUTC = time.UnixMilli(4000).UTC()
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, b)); err != nil {
		t.Fatal(err)
	}
	intervals, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(intervals) != 3 || intervals[1].StartMS != 1000 || intervals[2].StartMS != 3000 {
		t.Fatalf("edit queue: %+v %v", intervals, err)
	}
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Partial, a)); err != nil {
		t.Fatal(err)
	}
	if rev, com, n, q := importState(t, s); rev != 3 || com != "partial" || n != 1 || q != 5 {
		t.Fatalf("partial edit: %d %s %d %d", rev, com, n, q)
	}
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete)); err != nil {
		t.Fatal(err)
	}
	if rev, com, n, q := importState(t, s); rev != 4 || com != "complete" || n != 0 || q != 6 {
		t.Fatalf("empty complete: %d %s %d %d", rev, com, n, q)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenExisting(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if rev, com, n, q := importState(t, ro); rev != 4 || com != "complete" || n != 0 || q != 6 {
		t.Fatalf("restart: %d %s %d %d", rev, com, n, q)
	}
}
func TestScopedTimeImportRejectsUnverifiedCompleteAndRollsBack(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	scope := importScope()
	a := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 1000, 2000)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Partial, a)); err != nil {
		t.Fatal(err)
	}
	badActor := a
	badActor.ActorID = "github:999"
	badTime := a
	badTime.EndUTC = badTime.StartUTC.Add(-time.Second)
	badID := a
	badID.ID = "native-plaintext"
	badURL := a
	badURL.URL = "https://user:token@github.com/org/repo/issues/1"
	badTaskID := a
	badTaskID.TaskID = "url:"
	badTaskAlias := a
	badTaskAlias.URL = "https://github.com/org/repo/issues/2"
	for _, tc := range []struct {
		name     string
		scope    TimeImportScope
		snapshot clockolitime.AttributionSnapshot
	}{
		{"unverified", TimeImportScope{Destination: scope.Destination, StorageLogin: scope.StorageLogin, ActorKind: scope.ActorKind, ActorID: scope.ActorID}, importSnapshot(clockolitime.Complete)},
		{"duplicate", scope, importSnapshot(clockolitime.Complete, a, a)},
		{"actor", scope, importSnapshot(clockolitime.Complete, a, badActor)},
		{"time", scope, importSnapshot(clockolitime.Complete, a, badTime)},
		{"native id", scope, importSnapshot(clockolitime.Complete, badID)},
		{"credential URL", scope, importSnapshot(clockolitime.Complete, badURL)},
		{"empty URL task ID", scope, importSnapshot(clockolitime.Complete, badTaskID)},
		{"URL-derived task identity mismatch", scope, importSnapshot(clockolitime.Complete, badTaskAlias)},
		{"missing destination", TimeImportScope{StorageLogin: scope.StorageLogin, ActorKind: scope.ActorKind, ActorID: scope.ActorID, CompleteIndexValidated: true}, importSnapshot(clockolitime.Complete)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.ImportClockoliSnapshot(ctx, tc.scope, tc.snapshot); err == nil {
				t.Fatal("accepted invalid snapshot")
			}
			if rev, com, n, q := importState(t, s); rev != 1 || com != "partial" || n != 1 || q != 1 {
				t.Fatalf("rollback: %d %s %d %d", rev, com, n, q)
			}
		})
	}
	// A write failure after an upsert must roll the record and queue back too.
	if _, err := s.db.Exec(`CREATE TRIGGER fail_time_queue BEFORE INSERT ON time_invalidations BEGIN SELECT RAISE(FAIL,'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	changed := a
	changed.EndUTC = changed.EndUTC.Add(time.Second)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, changed)); err == nil {
		t.Fatal("accepted queue failure")
	}
	if rev, com, n, q := importState(t, s); rev != 1 || com != "partial" || n != 1 || q != 1 {
		t.Fatalf("late rollback: %d %s %d %d", rev, com, n, q)
	}
}
func TestScopedTimeImportHistoricalTaskAndManualDecision(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	scope := importScope()
	contextID := s.ScopedID("activity-key", "stable")
	choice := s.ScopedID("task", "manual")
	if err := s.SetAttributionOverride(ctx, contextID, choice); err != nil {
		t.Fatal(err)
	}
	first := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 1000, 2000)
	second := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1ME", "https://github.com/org/repo/issues/2", 1000000000, 1000001000)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, first)); err != nil {
		t.Fatal(err)
	}
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Partial, second)); err != nil {
		t.Fatal(err)
	}
	if rev, com, n, q := importState(t, s); rev != 2 || com != "partial" || n != 2 || q != 2 {
		t.Fatalf("historical discovery: %d %s %d %d", rev, com, n, q)
	}
	var got string
	if err := s.db.QueryRow(`SELECT choice_id FROM attribution_overrides WHERE context_id=?`, contextID).Scan(&got); err != nil || got != choice {
		t.Fatal(got, err)
	}
	// Separate scope cannot delete or overwrite the first scope's records.
	other := scope
	other.Destination = "local:other"
	if err := s.ImportClockoliSnapshot(ctx, other, importSnapshot(clockolitime.Complete)); err != nil {
		t.Fatal(err)
	}
	if rev, _, n, q := importState(t, s); rev != 2 || n != 2 || q != 2 {
		t.Fatalf("scope leak: %d %d %d", rev, n, q)
	}
	if err := s.AckTimeInvalidations(ctx, []int64{999999}); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing ack: %v", err)
	}
}

func TestScopedTimeImportIdenticalPartialThenEmptyComplete(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	scope := importScope()
	r := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/Org/Repo/issues/1", 1000, 2000)
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, r)); err != nil {
		t.Fatal(err)
	}
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Partial, r)); err != nil {
		t.Fatal(err)
	}
	if rev, com, n, q := importState(t, s); rev != 1 || com != "partial" || n != 1 || q != 1 {
		t.Fatalf("partial replay: %d %s %d %d", rev, com, n, q)
	}
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete)); err != nil {
		t.Fatal(err)
	}
	if rev, com, n, q := importState(t, s); rev != 2 || com != "complete" || n != 0 || q != 2 {
		t.Fatalf("empty completion: %d %s %d %d", rev, com, n, q)
	}
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete)); err != nil {
		t.Fatal(err)
	}
	if rev, _, n, q := importState(t, s); rev != 2 || n != 0 || q != 2 {
		t.Fatalf("empty replay: %d %d %d", rev, n, q)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) != 2 {
		t.Fatal(queue, err)
	}
	if err := s.AckTimeInvalidations(ctx, []int64{queue[0].ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	queue, err = reopened.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) != 1 {
		t.Fatal(queue, err)
	}
	var usage int64
	if err := reopened.db.QueryRow(`SELECT count(*) FROM usage_events`).Scan(&usage); err != nil || usage != 1 {
		t.Fatalf("unrelated usage changed: %d %v", usage, err)
	}
}

func TestScopedTimeImportPerRecordAliasAndNativePrivacy(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	scope := importScope()
	a := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/Org/Repo/issues/1", 1000, 2000)
	b := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1ME", "https://github.com/ORG/REPO/issues/2", 3000, 4000)
	a.TaskID = "github:stable-issue-id"
	b.TaskID = a.TaskID // Reused native task identity, different canonical URL.
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, a, b)); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT task_id,url_id,repo_id,issue_id FROM time_entries ORDER BY start_ms`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var taskA, taskB, urlA, urlB, repoA, repoB, issueA, issueB string
	if !rows.Next() || rows.Scan(&taskA, &urlA, &repoA, &issueA) != nil || !rows.Next() || rows.Scan(&taskB, &urlB, &repoB, &issueB) != nil || rows.Next() || rows.Err() != nil {
		t.Fatal("missing rows")
	}
	if taskA != taskB || urlA == urlB || repoA != repoB || issueA == issueB {
		t.Fatalf("row identity/alias mismatch")
	}
	for _, v := range []string{taskA, urlA, repoA, issueA} {
		if len(v) != 64 || strings.Contains(v, "github") {
			t.Fatalf("raw identity: %q", v)
		}
	}
}

func TestScopedTimeImportBareIdentityAndValidation(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	scope := importScope()
	r := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "owner/Project/task-slug", 1000, 2000)
	r.TaskKind = "url"
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, r)); err != nil {
		t.Fatal(err)
	}
	var urlID, repoID, issueID string
	if err := s.db.QueryRow(`SELECT url_id,repo_id,issue_id FROM time_entries`).Scan(&urlID, &repoID, &issueID); err != nil {
		t.Fatal(err)
	}
	if len(urlID) != 64 || repoID != "" || issueID != "" {
		t.Fatalf("bare identity must not imply GitHub evidence: %q %q %q", urlID, repoID, issueID)
	}
	for _, bad := range []string{"owner/project/not_valid", "owner/project/", "owner--bad/project/task", "https://user:token@example.com/task"} {
		invalid := r
		invalid.URL = bad
		invalid.TaskID = "url:" + bad
		if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, invalid)); err == nil {
			t.Fatalf("invalid alias accepted: %q", bad)
		}
	}
	withoutAlias := r
	withoutAlias.URL = ""
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, withoutAlias)); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT url_id,repo_id,issue_id FROM time_entries`).Scan(&urlID, &repoID, &issueID); err != nil {
		t.Fatal(err)
	}
	if len(urlID) != 64 || repoID != "" || issueID != "" {
		t.Fatal("bare ID projection mismatch")
	}
}

func TestPinnedMembershipRetiresWithoutHumanTime(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	scope := importScope()
	rec := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 1000, 2000)
	snapshot := importSnapshot(clockolitime.Complete, rec)
	if e := s.ImportClockoliSnapshot(ctx, scope, snapshot); e != nil {
		t.Fatal(e)
	}
	if _, e := s.db.Exec("update time_scopes set pinned_task='extra'"); e != nil {
		t.Fatal(e)
	}
	check := func(want int) {
		var n int
		if e := s.db.QueryRow("SELECT count(*) FROM " + authorizedTaskIDs + " WHERE task_id='extra'").Scan(&n); e != nil || n != want {
			t.Fatalf("membership %d, want %d, %v", n, want, e)
		}
		if _, _, entries, queue := importState(t, s); entries != 1 || queue != 1 {
			t.Fatal("pin changed human evidence")
		}
	}
	check(1)
	if e := s.ImportClockoliSnapshot(ctx, scope, snapshot); e != nil {
		t.Fatal(e)
	}
	check(0)
}
