package clockoligit

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

const (
	janID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	febID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	runID = "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	task1 = "https://github.com/team/work/issues/1"
	task2 = "https://github.com/team/work/issues/2"
)

func shadowFixtureRecord(id, task, date, start string, end any) map[string]any {
	state := "completed"
	if end == nil {
		state = "running"
	}
	return map[string]any{
		"schema_version": 1, "id": id, "record_type": "work",
		"actor":       map[string]any{"kind": "human", "id": "github:42", "name": "fixture-user"},
		"work_item":   map[string]any{"kind": "github_issue", "id": "url:" + task, "url": task, "title": "Fixture task"},
		"activity":    map[string]any{"state": state, "started_at": start, "ended_at": end, "local_date": date, "timezone": "Europe/Berlin"},
		"producer":    map[string]any{"kind": "browser_extension", "name": "clockoli-chrome", "version": "1"},
		"description": "", "metadata": map[string]any{}, "metrics": map[string]any{},
		"created_at": start, "updated_at": start,
	}
}

func writeShadowFixture(t *testing.T, f gitFixture, stage int) {
	t.Helper()
	fixtureGit(t, f.work, "checkout", "-q", fixtureBranch)
	write := func(path string, value any) {
		t.Helper()
		name := filepath.Join(f.work, filepath.FromSlash(path))
		if value == nil {
			if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			return
		}
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, append(b, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tasks := map[string]any{}
	entry := func(seconds int, id string) map[string]any {
		return map[string]any{"totalSeconds": seconds, "sessionCount": 1, "recordIds": []string{id}}
	}
	if stage == 0 {
		jan := shadowFixtureRecord(janID, task1, "2026-01-31", "2026-01-31T22:58:00.000Z", "2026-01-31T23:03:00.000Z")
		feb := shadowFixtureRecord(febID, task2, "2026-02-01", "2026-01-31T23:04:00.000Z", "2026-01-31T23:09:00.000Z")
		write("times/2026-01/fixture-user.jsonl", jan)
		write("times/2026-02/fixture-user.jsonl", feb)
		write("active/fixture-user.json", shadowFixtureRecord(runID, task2, "2026-02-01", "2026-01-31T23:12:00.000Z", nil))
		tasks[task1], tasks[task2] = entry(300, janID), entry(300, febID)
	} else {
		// A task merge moves the surviving historical record to task 1.
		// The older record is deleted and the remaining interval is edited.
		feb := shadowFixtureRecord(febID, task1, "2026-02-01", "2026-01-31T23:04:00.000Z", "2026-01-31T23:10:00.000Z")
		write("times/2026-01/fixture-user.jsonl", nil)
		write("times/2026-02/fixture-user.jsonl", feb)
		tasks[task1] = entry(360, febID)
		if stage == 2 {
			tasks[task1] = entry(361, febID)
		}
		if stage == 3 {
			write(".clockoli/user.json", map[string]any{"version": 1, "githubUserId": 42, "storageLogin": "other"})
		}
	}
	write(".clockoli/tasks.json", map[string]any{"version": 1, "storageLogin": "fixture-user", "tasks": tasks})
	fixtureGit(t, f.work, "add", "-A")
	fixtureGit(t, f.work, "commit", "-m", "Fixture work")
	fixtureGit(t, f.work, "push", f.bare, "refs/heads/"+fixtureBranch)
}

func TestGitShadowIncrementalAndOffline(t *testing.T) {
	f := setupFixture(t)
	fixtureGit(t, f.bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	writeShadowFixture(t, f, 0)
	root := privateTestRoot(t)
	if got := shadowHealth(filepath.Join(root, connectionDir), time.Now()); got.State != "not_configured" {
		t.Fatalf("missing configuration: %+v", got)
	}
	if err := initialize(context.Background(), root, strings.NewReader(fixtureRemote+"\ny\n"), io.Discard, runCommand); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, connectionDir)
	ctx := context.Background()
	now := time.Now()
	before := f.refs(t)
	initial := refreshShadow(ctx, dir, now, true, nil, runCommand)
	if initial.State != "ready" || initial.Records != 2 || initial.Tasks != 2 || !initial.Running ||
		initial.Fetches != 1 || initial.ParsedFiles != 6 || initial.PayloadBytes == 0 {
		t.Fatalf("initial: %+v", initial)
	}
	if after := f.refs(t); after != before {
		t.Fatal("shadow changed remote refs")
	}
	cfg, _, err := readConnection(dir)
	if err != nil {
		t.Fatal(err)
	}
	cache, err := readShadowTree(filepath.Join(dir, shadowCache), cfg)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := cache.snapshot()
	from := time.Date(2026, 1, 31, 23, 0, 0, 0, time.UTC)
	to := from.Add(15 * time.Minute)
	totals := GitWindow(snapshot, from, to)
	if totals.Records != 2 || totals.Tasks != 2 || totals.HumanMS != 8*60*1000 || snapshot.Active.ID != runID {
		t.Fatalf("month boundary: %+v, timer %+v", totals, snapshot.Active)
	}
	warm := refreshShadow(ctx, dir, now.Add(time.Minute), true, nil, runCommand)
	if warm.State != "ready" || warm.Head != initial.Head || warm.Fetches != 0 || warm.ParsedFiles != 0 || warm.PayloadBytes != 0 {
		t.Fatalf("unchanged: %+v", warm)
	}
	shouldNotRun := func(context.Context, string, []string, int, string, ...string) (string, error) {
		t.Error("skipped shadow cycle started a command")
		return "", nil
	}
	if got := refreshShadow(ctx, dir, now.Add(2*time.Minute), false, nil, shouldNotRun); got.Head != initial.Head {
		t.Fatalf("debounce: %+v", got)
	}
	lock, err := lockShadow(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = refreshShadow(ctx, dir, now.Add(2*time.Minute), true, nil, shouldNotRun)
	lock.Close()
	if err := writePrivate(dir, shadowDisabled, func(io.Writer) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := refreshShadow(ctx, dir, now.Add(2*time.Minute), true, nil, shouldNotRun); got.State != "disabled" {
		t.Fatalf("disable: %+v", got)
	}
	if err := os.Remove(filepath.Join(dir, shadowDisabled)); err != nil {
		t.Fatal(err)
	}
	writeShadowFixture(t, f, 1)
	before = f.refs(t)
	updated := refreshShadow(ctx, dir, now.Add(16*time.Minute), false, nil, runCommand)
	if updated.State != "ready" || updated.Head == initial.Head || updated.Records != 1 || updated.Tasks != 1 ||
		updated.ParsedFiles != 2 || updated.ReusedFiles != 3 || updated.Fetches != 2 {
		t.Fatalf("updated: %+v", updated)
	}
	if after := f.refs(t); after != before {
		t.Fatal("incremental shadow changed remote refs")
	}
	cache, err = readShadowTree(filepath.Join(dir, shadowCache), cfg)
	if err != nil {
		t.Fatal(err)
	}
	records := cache.snapshot().Records
	if len(records) != 1 || records[0].ID != febID || records[0].URL != task1 || !records[0].EndUTC.Equal(from.Add(10*time.Minute)) {
		t.Fatalf("merged or edited record lost: %+v", records)
	}
	writeShadowFixture(t, f, 2)
	invalid := refreshShadow(ctx, dir, now.Add(32*time.Minute), false, nil, runCommand)
	if invalid.State != "failed" || invalid.Reason != "index_history_mismatch" || invalid.Head != updated.Head || invalid.Freshness != "stale" {
		t.Fatalf("invalid snapshot displaced valid data: %+v", invalid)
	}
	writeShadowFixture(t, f, 3)
	owner := refreshShadow(ctx, dir, now.Add(48*time.Minute), false, nil, runCommand)
	if owner.State != "failed" || owner.Reason != "branch_ownership_changed" || owner.Head != updated.Head {
		t.Fatalf("ownership change was accepted: %+v", owner)
	}
	t.Setenv("CLOCKOLI_TEST_SSH_FAILURE", "1")
	offline := refreshShadow(ctx, dir, now.Add(64*time.Minute), false, nil, runCommand)
	if offline.State != "failed" || offline.Reason != "ssh_unavailable" || offline.Head != updated.Head ||
		offline.Freshness != "stale" || offline.Records != 1 {
		t.Fatalf("offline fallback: %+v", offline)
	}
}

func TestGitShadowCompare(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	record := clockolitime.Record{ID: janID, TaskID: "url:" + task1, URL: task1, Title: "Old name", StartUTC: now.Add(-time.Hour), EndUTC: now}
	updated := record
	updated.EndUTC = now.Add(-time.Minute)
	updated.Title = "Updated name"
	active := clockolitime.Record{ID: runID, TaskID: record.TaskID, StartUTC: now}
	b := clockolitime.TransportSnapshot{ObservedAt: now,
		Repository:           clockolitime.RepositoryScope{HeadSHA: "before", Branch: fixtureBranch, StorageLogin: "fixture-user"},
		Snapshot:             clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}},
		RelationshipMetadata: []byte("sealed graph"),
		Provisional:          clockolitime.ProvisionalActiveContext{Local: &active},
	}
	s := ShadowSnapshot{Head: "after", PersonalHeads: []string{"before"}, Branch: fixtureBranch, Login: "fixture-user", Records: []clockolitime.Record{updated}}
	c := Compare(s, b, now.Add(-30*time.Minute), now)
	if c.TasksBoth != 1 || c.RecordsBoth != 1 || c.EndDifferences != 1 || c.TaskTitleDifferences != 1 || c.MetadataDifferences != 1 ||
		c.Git.HumanMS != 29*60*1000 || c.Bridge.HumanMS != 30*60*1000 || c.Active != "browser_local_timer_differs" ||
		!c.BridgeRelationships || c.RevisionRelation != "previous_verified_git_commit" || c.State != "different_revisions_record_discrepancy" {
		t.Fatalf("comparison: %+v", c)
	}
	s.Head = "before"
	c = Compare(s, b, now.Add(-30*time.Minute), now)
	if c.State != "same_revision_record_discrepancy" {
		t.Fatalf("same revision: %+v", c)
	}
	s.Login = "other"
	if c := Compare(s, b, now.Add(-time.Hour), now); c.State != "different_storage_scope" || c.Git != nil {
		t.Fatalf("other repository scope compared: %+v", c)
	}
}
