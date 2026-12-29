//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"
)

func verifiedEvidenceCursor(t *testing.T, s *Store, source string) *CursorState {
	t.Helper()
	cursor, present, err := s.Cursor(context.Background(), source)
	if err != nil || !present {
		t.Fatalf("published cursor unavailable: %v", err)
	}
	return &cursor
}

func TestTimeEvidenceRepositoryAndBranchAreConservative(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	source, err := s.SourceID("codex", "jsonl", "synthetic-codex-evidence")
	if err != nil {
		t.Fatal(err)
	}
	b := batch(source)
	b.Source.Harness = "codex"
	b.Observations = []Observation{{ID: s.ScopedID("observation", "evidence"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 125}}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	a := timeInput("issue-one", 100, 200)
	other := timeInput("issue-other-repo", 100, 200)
	other.TaskID = "url:https://github.com/elsewhere/other/issues/1"
	other.TaskURL = "https://github.com/elsewhere/other/issues/1"
	other.Repository = "elsewhere/other"
	if _, err := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{a, other}, true); err != nil {
		t.Fatal(err)
	}
	needed, err := s.TimeSourceEvidenceNeeded(ctx, source, 100, 200)
	if err != nil || !needed {
		t.Fatalf("fresh source not selected for targeted enrichment: %v %v", needed, err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, source, b.Sessions[0].ID, verifiedEvidenceCursor(t, s, source), 100, "acme/project", "1"); err != nil {
		t.Fatal(err)
	}
	needed, err = s.TimeSourceEvidenceNeeded(ctx, source, 100, 200)
	if err != nil || needed {
		t.Fatalf("source reread despite current keyed context: %v %v", needed, err)
	}
	for i := 0; i < 10; i++ {
		result, err := s.ReconcileTime(ctx, 100, 200, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !result.Partial {
			break
		}
	}
	x, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || x.Status != "unmatched" || len(x.Candidates) != 1 || x.Candidates[0].Confidence != "medium" || x.Candidates[0].Method != "repository_branch_issue" {
		t.Fatalf("branch evidence must narrow, not auto-assign: %+v %v", x, err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, source, b.Sessions[0].ID, verifiedEvidenceCursor(t, s, source), 100, "elsewhere/other", "2"); err != nil {
		t.Fatal(err)
	}
	pending, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || pending.Status != "pending" || len(pending.Candidates) != 0 {
		t.Fatalf("same-anchor metadata edit exposed stale match: %+v %v", pending, err)
	}
	if err := s.DecideTime(ctx, b.Observations[0].ID, x.Candidates[0].TaskID, "reject"); err != nil {
		t.Fatal(err)
	}
	x, err = s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || x.Status != "unmatched" || len(x.Candidates) != 0 {
		t.Fatalf("conflicting branch and rejection bypassed: %+v %v", x, err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, source, b.Sessions[0].ID, verifiedEvidenceCursor(t, s, source), 100, "../../private", "1"); err == nil {
		t.Fatal("accepted unsafe repository coordinate")
	}
}

func TestTimeEvidenceDoesNotSpanMultiDaySessionOrStaleGeneration(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	source, err := s.SourceID("codex", "jsonl", "synthetic-long-session")
	if err != nil {
		t.Fatal(err)
	}
	b := batch(source)
	b.Source.Harness = "codex"
	b.Observations = []Observation{
		{ID: s.ScopedID("observation", "early"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 125},
		{ID: s.ScopedID("observation", "late"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 2*24*60*60*1000 + 125},
	}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	a := timeInput("early", 100, 200)
	late := timeInput("late", 2*24*60*60*1000+100, 2*24*60*60*1000+200)
	if _, err := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{a, late}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, source, b.Sessions[0].ID, verifiedEvidenceCursor(t, s, source), 100, "elsewhere/other", ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		result, err := s.ReconcileTime(ctx, 100, late.EndMS, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !result.Partial {
			break
		}
	}
	early, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(early.Candidates) != 0 {
		t.Fatalf("repository mismatch accepted near session start: %+v %v", early, err)
	}
	distant, err := s.ExplainTime(ctx, b.Observations[1].ID)
	if err != nil || len(distant.Candidates) != 1 || distant.Candidates[0].Confidence != "low" {
		t.Fatalf("initial branch propagated across days: %+v %v", distant, err)
	}
	if _, err := s.db.Exec(`UPDATE sources SET generation=generation+1 WHERE source_id=?`, source); err != nil {
		t.Fatal(err)
	}
	task := s.ScopedID("time-task", "repo-1", a.TaskKind, a.TaskID)
	if err := s.DecideTime(ctx, b.Observations[0].ID, task, "reject"); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideTime(ctx, b.Observations[0].ID, task, "unreject"); err != nil {
		t.Fatal(err)
	}
	early, err = s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(early.Candidates) != 1 || early.Candidates[0].Confidence != "low" {
		t.Fatalf("stale source evidence survived generation change: %+v %v", early, err)
	}
}

func TestTimeIssueEvidenceSupportsProviderQualifiedTaskIdentity(t *testing.T) {
	s, _, _ := fixture(t)
	input := timeInput("provider-task", 100, 200)
	input.TaskID = "github:acme/project#1"
	if key := s.timeTaskIssueKey(input); key == "" {
		t.Fatal("canonical issue URL lost merely because stable task ID is provider-qualified")
	}
	input.TaskURL = "https://github.com/acme/project/issues/2?unverified=1"
	if key := s.timeTaskIssueKey(input); key != "" {
		t.Fatal("noncanonical URL supplied issue evidence")
	}
}

func TestTimeRepositoryEvidenceDoesNotElevateGenericNestedPage(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	source, err := s.SourceID("codex", "jsonl", "synthetic-generic-url")
	if err != nil {
		t.Fatal(err)
	}
	b := batch(source)
	b.Source.Harness = "codex"
	b.Observations = []Observation{{ID: s.ScopedID("observation", "generic-page"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 125}}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	entry := timeInput("generic-page", 100, 200)
	entry.TaskKind = "url"
	entry.TaskURL = "https://github.com/acme/project/actions/runs/123"
	entry.TaskID = "url:" + entry.TaskURL
	if _, err := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{entry}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, source, b.Sessions[0].ID, verifiedEvidenceCursor(t, s, source), 100, "acme/project", "123"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		r, err := s.ReconcileTime(ctx, 100, 200, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Partial {
			break
		}
	}
	x, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || x.Status != "unmatched" || len(x.Candidates) != 1 || x.Candidates[0].Method != "temporal_overlap" || x.Candidates[0].Confidence != "low" {
		t.Fatalf("generic GitHub page was mistaken for verified issue: %+v %v", x, err)
	}
}

func TestTimeEvidenceFollowsOverlappingRecordNotStableTask(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	source, err := s.SourceID("codex", "jsonl", "synthetic-provider-url-edit")
	if err != nil {
		t.Fatal(err)
	}
	b := batch(source)
	b.Source.Harness = "codex"
	b.Observations = []Observation{
		{ID: s.ScopedID("observation", "before-url-edit"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 125},
		{ID: s.ScopedID("observation", "after-url-edit"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 325},
	}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	a := timeInput("before-url-edit", 100, 200)
	a.TaskID = "provider:stable-task"
	a.Repository = "AcMe/PrOjEcT"
	a.TaskURL = "https://github.com/ACME/PROJECT/issues/1"
	c := timeInput("after-url-edit", 300, 400)
	c.TaskID = a.TaskID
	c.Repository = "ELSEWHERE/OTHER"
	c.TaskURL = "https://github.com/Elsewhere/Other/issues/2"
	if _, err := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{a, c}, true); err != nil {
		t.Fatal(err)
	}
	var firstIssue, secondIssue string
	scope := s.ScopedID("time-scope", "repo-1", "human", "user-1")
	if err := s.db.QueryRow(`SELECT issue_id FROM time_entries WHERE id=?`, s.ScopedID("time-record", scope, a.RecordID)).Scan(&firstIssue); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT issue_id FROM time_entries WHERE id=?`, s.ScopedID("time-record", scope, c.RecordID)).Scan(&secondIssue); err != nil {
		t.Fatal(err)
	}
	if firstIssue == "" || secondIssue == "" || firstIssue == secondIssue {
		t.Fatalf("issue identity must be keyed per record: %q %q", firstIssue, secondIssue)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, source, b.Sessions[0].ID, verifiedEvidenceCursor(t, s, source), 100, "ACME/PROJECT", "1"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		r, err := s.ReconcileTime(ctx, 100, 400, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Partial {
			break
		}
	}
	before, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(before.Candidates) != 1 || before.Candidates[0].Confidence != "medium" || before.Candidates[0].Method != "repository_branch_issue" {
		t.Fatalf("old interval issue: %+v %v", before, err)
	}
	after, err := s.ExplainTime(ctx, b.Observations[1].ID)
	if err != nil || len(after.Candidates) != 0 {
		t.Fatalf("new repository was not excluded: %+v %v", after, err)
	}
	if err := s.DecideTime(ctx, b.Observations[0].ID, before.Candidates[0].TaskID, "confirm"); err != nil {
		t.Fatal(err)
	}
	// The rolling window below does not include the old observation.
	if err := s.UpsertTimeSourceEvidence(ctx, source, b.Sessions[0].ID, verifiedEvidenceCursor(t, s, source), 300, "elsewhere/other", "2"); err != nil {
		t.Fatal(err)
	}
	for _, obs := range b.Observations {
		pending, err := s.ExplainTime(ctx, obs.ID)
		if err != nil || pending.Status != "pending" || len(pending.Candidates) != 0 {
			t.Fatalf("stale candidate visible before queued recomputation: %+v %v", pending, err)
		}
	}
	for i := 0; i < 10; i++ {
		r, err := s.ReconcileTime(ctx, 300, 400, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Partial {
			break
		}
	}
	before, err = s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || before.Status != "assigned" || len(before.Candidates) != 1 || before.TaskID != before.Candidates[0].TaskID || before.Candidates[0].Confidence != "low" {
		t.Fatalf("old anchor left stale match or lost manual confirmation: %+v %v", before, err)
	}
	after, err = s.ExplainTime(ctx, b.Observations[1].ID)
	if err != nil || len(after.Candidates) != 1 || after.Candidates[0].Confidence != "medium" || after.Candidates[0].Method != "repository_branch_issue" {
		t.Fatalf("new interval issue: %+v %v", after, err)
	}
}

func TestTimeEvidenceConflictingOverlapsNeverExcludeOrElevate(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	source, err := s.SourceID("codex", "jsonl", "synthetic-conflicting-records")
	if err != nil {
		t.Fatal(err)
	}
	b := batch(source)
	b.Source.Harness = "codex"
	b.Observations = []Observation{{ID: s.ScopedID("observation", "conflicting"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 125}}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	a := timeInput("overlap-one", 100, 200)
	a.TaskID = "provider:stable-task"
	c := timeInput("overlap-two", 100, 200)
	c.TaskID = a.TaskID
	c.TaskURL = "https://github.com/elsewhere/other/issues/2"
	c.Repository = "elsewhere/other"
	if _, err := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{a, c}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, source, b.Sessions[0].ID, verifiedEvidenceCursor(t, s, source), 100, "acme/project", "1"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		r, err := s.ReconcileTime(ctx, 100, 200, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Partial {
			break
		}
	}
	x, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(x.Candidates) != 1 || x.Candidates[0].Confidence != "low" {
		t.Fatalf("conflicting repositories must be unknown: %+v %v", x, err)
	}
	c.Repository = "acme/project"
	c.TaskURL = "https://github.com/acme/project/issues/2"
	c.UpdatedAt = "2026-01-02T00:00:00Z"
	if _, err := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{a, c}, true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		r, err := s.ReconcileTime(ctx, 100, 200, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Partial {
			break
		}
	}
	x, err = s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(x.Candidates) != 1 || x.Candidates[0].Confidence != "low" {
		t.Fatalf("conflicting issues in one repository must be unknown: %+v %v", x, err)
	}
}

func TestTimeEvidenceV9MigrationAddsPerEntryIssueKey(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	scope := s.ScopedID("time-scope", "synthetic-v9")
	entry := s.ScopedID("time-record", "synthetic-v9")
	for _, q := range []string{
		`DROP TABLE time_entries`,
		`CREATE TABLE time_entries (id TEXT PRIMARY KEY, scope_id TEXT NOT NULL REFERENCES time_scopes(id), task_id TEXT NOT NULL, repo_id TEXT NOT NULL, start_ms INTEGER NOT NULL, end_ms INTEGER NOT NULL CHECK(end_ms>=start_ms), source_revision TEXT NOT NULL, seen_revision INTEGER NOT NULL)`,
		`PRAGMA user_version=9`,
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO time_scopes(id,revision) VALUES(?,1)`, scope); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO time_entries(id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision) VALUES(?,?,?,?,?,?,?,1)`, entry, scope, s.ScopedID("time-task", "synthetic-v9"), s.ScopedID("time-repo", "acme/project"), 100, 200, s.ScopedID("time-revision", "synthetic-v9")); err != nil {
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
	var issue string
	if err := reopened.db.QueryRowContext(ctx, `SELECT issue_id FROM time_entries WHERE id=?`, entry).Scan(&issue); err != nil || issue != "" {
		t.Fatalf("v9 row was not preserved with unknown issue: %q %v", issue, err)
	}
	var version int
	if err := reopened.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("v9 migration version: %d %v", version, err)
	}
}
