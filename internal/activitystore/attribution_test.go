//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestTimeImportV10MigrationAndRollback(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	base, _, err := s.Cursor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"DROP TABLE time_invalidations", "DROP TABLE time_entries", "DROP TABLE time_scopes", "DROP TRIGGER attribution_source_changed", "DROP TABLE attribution_overrides", "CREATE TABLE attribution_overrides (context_id TEXT PRIMARY KEY,choice_id TEXT NOT NULL)", "PRAGMA user_version=9"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if old, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		if old != nil {
			old.Close()
		}
		t.Fatalf("old schema: %v", err)
	}
	upgraded, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := upgraded.Cursor(ctx, id); err != nil || !ok || got != base {
		t.Fatalf("lost evidence: %+v %v", got, err)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	// Late verifier failure rolls DDL and user_version back together.
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"DROP TABLE time_invalidations", "DROP TABLE time_entries", "DROP TABLE time_scopes", "DROP TRIGGER attribution_source_changed", "DROP TABLE attribution_overrides", "CREATE TABLE attribution_overrides (context_id TEXT PRIMARY KEY,choice_id TEXT NOT NULL)", "PRAGMA user_version=9"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if _, err := db.Exec(`UPDATE key_verifier SET verifier=?`, strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	if bad, err := Open(ctx, opts); err == nil {
		bad.Close()
		t.Fatal("bad verifier accepted")
	}
	var version, count int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 9 {
		t.Fatalf("rollback version %d %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='time_entries'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial DDL %d %v", count, err)
	}
}

func TestAttributionMigrationAtomicAndPreservesEvidence(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Observations[0].ID = strings.Repeat("1", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"DROP TRIGGER attribution_source_changed", "DROP TABLE attribution_activity_fts", "DROP TABLE attribution_activities", "DROP TABLE attribution_task_fts", "DROP TABLE attribution_tasks", "DROP TABLE attribution_segments", "DROP TABLE attribution_predictions", "DROP TABLE attribution_overrides", "DROP TABLE attribution_usage", "PRAGMA user_version=8"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if old, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		if old != nil {
			old.Close()
		}
		t.Fatalf("old schema: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version, n int
	if err := reopened.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("version %d %v", version, err)
	}
	if err := reopened.db.QueryRow(`SELECT count(*) FROM observations`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("evidence %d %v", n, err)
	}
	if _, ok, err := reopened.Stage(ctx, id); err != nil || !ok {
		t.Fatalf("stage lost %v", err)
	}
	// Fail late verification: all v9 DDL and the schema version must roll back.
	if _, err := reopened.db.Exec(`UPDATE key_verifier SET verifier=?`, strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"DROP TRIGGER attribution_source_changed", "DROP TABLE attribution_activity_fts", "DROP TABLE attribution_activities", "DROP TABLE attribution_task_fts", "DROP TABLE attribution_tasks", "DROP TABLE attribution_segments", "DROP TABLE attribution_predictions", "DROP TABLE attribution_overrides", "DROP TABLE attribution_usage", "PRAGMA user_version=8"} {
		if _, err := reopened.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if bad, err := Open(ctx, opts); err == nil {
		bad.Close()
		t.Fatal("bad verifier accepted")
	}
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 8 {
		t.Fatalf("rollback version %d %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='attribution_tasks'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("partial DDL %d %v", n, err)
	}
}

func TestAttributionIndexReplacementAndPrivacy(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	b := batch(id)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, id)
	a := IndexedActivity{ID: s.ScopedID("index", "one"), Text: "safe alpha"}
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{a}); err != nil {
		t.Fatal(err)
	}
	found, err := s.SearchActivities(ctx, `alpha" OR *`, 10)
	if err != nil || len(found) != 0 {
		t.Fatalf("unescaped query %v %v", found, err)
	}
	found, err = s.SearchActivities(ctx, "alpha", 10)
	if err != nil || len(found) != 1 || found[0].ID != a.ID || found[0].Text != "" {
		t.Fatalf("search %v %v", found, err)
	}
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{{ID: s.ScopedID("index", "two"), Text: "safe beta"}}); err != nil {
		t.Fatal(err)
	}
	found, err = s.SearchActivities(ctx, "alpha", 10)
	if err != nil || len(found) != 0 {
		t.Fatalf("old index %v %v", found, err)
	}
	next := batch(id)
	next.Source.Generation++
	next.Expected = &cursor
	next.Replace = true
	if err := s.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	found, err = s.SearchActivities(ctx, "beta", 10)
	if err != nil || len(found) != 0 {
		t.Fatalf("stale generation %v %v", found, err)
	}
	var stale int
	if err := s.db.QueryRow(`SELECT count(*) FROM attribution_activities`).Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("stale derived row: %d %v", stale, err)
	}
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{a}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale CAS %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenExisting(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if found, err := ro.ListActivities(ctx, 10); err != nil || len(found) != 0 {
		t.Fatalf("read-only stale %v %v", found, err)
	}
}

func TestUnchangedTaskRevisionAndOneProviderCallUsage(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	taskA := s.ScopedID("task", "a")
	taskB := s.ScopedID("task", "b")
	for _, id := range []string{taskA, taskB} {
		revision, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: id, Text: "safe task"}, 0)
		if err != nil || revision != 1 {
			t.Fatalf("create task: %d %v", revision, err)
		}
	}
	revision, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: taskA, Text: "safe task"}, 1)
	if err != nil || revision != 1 {
		t.Fatalf("unchanged task must retain cache revision: %d %v", revision, err)
	}
	contextID := s.ScopedID("context", "one-provider-invocation")
	call := AttributionInvocation{ID: s.ScopedID("invocation", "one"), ContextID: contextID, ModelID: "codex", PromptVersion: "v1", InputTokens: 7, OutputTokens: 5}
	for _, id := range []string{taskA, taskB} {
		call.Predictions = append(call.Predictions, AttributionPrediction{ContextID: contextID, CandidateID: id, ModelID: "codex", PromptVersion: "v1", TaskRevision: 1, ChoiceID: id})
	}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatalf("save call: %v", err)
	}
	usage, err := s.AttributionUsageTotal(ctx)
	if err != nil || usage != 12 {
		t.Fatalf("one provider call multiplied usage across candidates: %d %v", usage, err)
	}
}

func TestAttributionInvocationReplayAndEmptyDecisions(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	a, b := s.ScopedID("task", "replay-a"), s.ScopedID("task", "replay-b")
	for _, id := range []string{a, b} {
		if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: id, Text: "safe task"}, 0); err != nil {
			t.Fatal(err)
		}
	}
	call := AttributionInvocation{ID: s.ScopedID("invocation", "replay"), ContextID: s.ScopedID("context", "replay"), ModelID: "model", PromptVersion: "v1", InputTokens: 11, OutputTokens: 3}
	for _, id := range []string{a, b} {
		call.Predictions = append(call.Predictions, AttributionPrediction{ContextID: call.ContextID, CandidateID: id, ModelID: call.ModelID, PromptVersion: call.PromptVersion, TaskRevision: 1, ChoiceID: a})
	}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatalf("identical replay: %v", err)
	}
	second := call
	second.ID = s.ScopedID("invocation", "another-call")
	second.Predictions = nil
	second.InputTokens = 4
	second.OutputTokens = 1
	if err := s.SaveAttributionInvocation(ctx, second); err != nil {
		t.Fatalf("second call in same context: %v", err)
	}
	duplicate := call
	duplicate.ID = s.ScopedID("invocation", "duplicate-choice")
	if err := s.SaveAttributionInvocation(ctx, duplicate); !errors.Is(err, ErrConflict) {
		t.Fatalf("decision reused across calls: %v", err)
	}
	stale := call
	stale.ID = s.ScopedID("invocation", "stale-decision")
	stale.Predictions = []AttributionPrediction{{ContextID: call.ContextID, CandidateID: s.ScopedID("task", "missing"), ModelID: call.ModelID, PromptVersion: call.PromptVersion, TaskRevision: 1, ChoiceID: a}}
	if err := s.SaveAttributionInvocation(ctx, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing candidate: %v", err)
	}
	for _, id := range []string{duplicate.ID, stale.ID} {
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM attribution_usage WHERE id=?`, id).Scan(&count); err != nil || count != 0 {
			t.Fatalf("failed call persisted usage: %d %v", count, err)
		}
	}
	for _, mutate := range []func(*AttributionInvocation){
		func(v *AttributionInvocation) { v.InputTokens++ },
		func(v *AttributionInvocation) { v.Predictions[0].ChoiceID = b },
		func(v *AttributionInvocation) { v.Predictions = v.Predictions[:1] },
		func(v *AttributionInvocation) {
			v.ContextID = s.ScopedID("context", "different")
			for i := range v.Predictions {
				v.Predictions[i].ContextID = v.ContextID
			}
		},
	} {
		other := call
		other.Predictions = append([]AttributionPrediction(nil), call.Predictions...)
		mutate(&other)
		if err := s.SaveAttributionInvocation(ctx, other); !errors.Is(err, ErrConflict) {
			t.Fatalf("conflicting replay accepted: %v", err)
		}
	}
	noChoice := AttributionInvocation{ID: s.ScopedID("invocation", "no-choice"), ContextID: call.ContextID, ModelID: "model", PromptVersion: "v1", InputTokens: 2, OutputTokens: 1}
	if err := s.SaveAttributionInvocation(ctx, noChoice); err != nil {
		t.Fatalf("usage without decision: %v", err)
	}
	if err := s.SaveAttributionInvocation(ctx, noChoice); err != nil {
		t.Fatalf("empty replay: %v", err)
	}
	if n, err := s.AttributionUsageTotal(ctx); err != nil || n != 22 {
		t.Fatalf("invocation usage: %d %v", n, err)
	}
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: a, Text: "safe task"}, 1); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.AttributionDecision(ctx, call.Predictions[0]); err != nil || !ok || got.ChoiceID != a {
		t.Fatalf("unchanged task invalidated decision: %+v %v %v", got, ok, err)
	}
	if rev, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: a, Text: "safe changed"}, 1); err != nil || rev != 2 {
		t.Fatalf("changed task revision: %d %v", rev, err)
	}
	if _, ok, err := s.AttributionDecision(ctx, call.Predictions[0]); err != nil || ok {
		t.Fatalf("changed task retained decision: %v %v", ok, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenExisting(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if n, err := ro.AttributionUsageTotal(ctx); err != nil || n != 22 {
		t.Fatalf("reopened invocation usage: %d %v", n, err)
	}
}

func TestAttributionSegmentRevisionAndSourceDeletion(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	b := batch(id)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, id)
	taskID := s.ScopedID("task", "segment")
	rev, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: taskID, Text: "safe segment"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	seg := AttributionSegment{ID: s.ScopedID("segment", "one"), SourceID: id, StartMS: 100, EndMS: 200, TaskID: taskID, TaskRevision: rev}
	// Native evidence and imported task interval both authorize publication.
	if _, err := s.db.Exec(`INSERT INTO time_scopes(id,revision,last_complete_revision,last_completeness) VALUES(?,1,1,'complete')`, s.ScopedID("scope", "segment")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO time_entries(id,scope_id,task_id,task_kind_id,url_id,repo_id,issue_id,issue_kind,start_ms,end_ms,seen_revision) VALUES(?,?,?,?,?,?,?,'unknown',100,200,1)`, s.ScopedID("entry", "segment"), s.ScopedID("scope", "segment"), taskID, taskID, taskID, taskID, taskID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceAttributionSegments(ctx, id, cursor, []AttributionSegment{seg}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListAttributionSegments(ctx, 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("segment %v %v", got, err)
	}
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: taskID, Text: "safe changed"}, rev); err != nil {
		t.Fatal(err)
	}
	got, err = s.ListAttributionSegments(ctx, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("old revision %v %v", got, err)
	}
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{{ID: s.ScopedID("index", "delete"), Text: "safe deletion"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM sources WHERE source_id=?`, id); err != nil {
		t.Fatal(err)
	}
	found, err := s.SearchActivities(ctx, "deletion", 10)
	if err != nil || len(found) != 0 {
		t.Fatalf("deleted source %v %v", found, err)
	}
	for _, table := range []string{"attribution_activities", "attribution_activity_fts", "attribution_segments"} {
		var count int
		if err := s.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("deleted source retained %s: %d %v", table, count, err)
		}
	}
}

func TestAttributionIndexValidationAndRollback(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, id)
	good := IndexedActivity{ID: s.ScopedID("index", "good"), Text: "safe retained"}
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{good}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{{ID: s.ScopedID("index", "large"), Text: strings.Repeat("x", 2049)}}); err == nil {
		t.Fatal("oversized content accepted")
	}
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{{ID: good.ID, Text: "safe changed"}, {ID: good.ID, Text: "duplicate"}}); err == nil {
		t.Fatal("duplicate accepted")
	}
	other := s.ScopedID("source", "absent")
	if err := s.ReplaceIndexedActivities(ctx, other, cursor, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("absent CAS %v", err)
	}
	found, err := s.SearchActivities(ctx, "retained", 10)
	if err != nil || len(found) != 1 {
		t.Fatalf("rollback %v %v", found, err)
	}
}

func TestAttributionMigrationRejectsNonFTSTable(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	for _, q := range []string{"DROP TRIGGER attribution_source_changed", "DROP TABLE attribution_activity_fts", "CREATE TABLE attribution_activity_fts(text TEXT)", "PRAGMA user_version=8"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if opened, err := Open(ctx, opts); err == nil {
		opened.Close()
		t.Fatal("non-FTS table accepted")
	}
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 8 {
		t.Fatalf("version changed %d %v", version, err)
	}
}

func TestAttributionIndexHiddenAfterStagePromotion(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	b := batch(id)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, id)
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{{ID: s.ScopedID("index", "stage"), Text: "safe staged"}}); err != nil {
		t.Fatal(err)
	}
	next := batch(id)
	next.Source.Generation++
	next.Observations[0].ID = s.ScopedID("observation", "stage")
	next.Usage[0].ID = s.ScopedID("usage", "stage")
	if err := s.RestartStage(ctx, StageBatch{Base: cursor, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, ok, err := s.Stage(ctx, id)
	if err != nil || !ok {
		t.Fatalf("stage %v", err)
	}
	if err := s.PromoteStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	found, err := s.SearchActivities(ctx, "staged", 10)
	if err != nil || len(found) != 0 {
		t.Fatalf("stale after promotion %v %v", found, err)
	}
	var stale int
	if err := s.db.QueryRow(`SELECT count(*) FROM attribution_activities`).Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("stage promotion retained derived row: %d %v", stale, err)
	}
}

func TestAttributionTaskRevisionOverrideAndExactUsage(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	tid := s.ScopedID("task", "synthetic")
	rev, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: tid, Text: "safe project"}, 0)
	if err != nil || rev != 1 {
		t.Fatalf("upsert %d %v", rev, err)
	}
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: tid, Text: "other"}, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("CAS %v", err)
	}
	pred := AttributionPrediction{ContextID: s.ScopedID("context", "one"), CandidateID: tid, ModelID: "model-v1", PromptVersion: "v1", TaskRevision: rev, ChoiceID: tid}
	call := AttributionInvocation{ID: s.ScopedID("invocation", "one"), ContextID: pred.ContextID, ModelID: pred.ModelID, PromptVersion: pred.PromptVersion, InputTokens: 5, OutputTokens: 2, Predictions: []AttributionPrediction{pred}}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAttributionInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	if n, err := s.AttributionUsageTotal(ctx); err != nil || n != 7 {
		t.Fatalf("usage %d %v", n, err)
	}
	got, ok, err := s.AttributionDecision(ctx, pred)
	if err != nil || !ok || got.ChoiceID != tid {
		t.Fatalf("cache %+v %v %v", got, ok, err)
	}
	if err := s.SetAttributionOverride(ctx, pred.ContextID, tid); err != nil {
		t.Fatal(err)
	}
	got, ok, err = s.AttributionDecision(ctx, pred)
	if err != nil || !ok || !got.Manual || got.ChoiceID != tid {
		t.Fatalf("override %+v %v %v", got, ok, err)
	}
	rev, err = s.UpsertAttributionTask(ctx, AttributionTask{ID: tid, Text: "safe revised"}, rev)
	if err != nil || rev != 2 {
		t.Fatalf("revision %d %v", rev, err)
	}
	if err := s.ClearAttributionOverride(ctx, pred.ContextID); err != nil {
		t.Fatal(err)
	}
	_, ok, err = s.AttributionDecision(ctx, pred)
	if err != nil || ok {
		t.Fatalf("stale prediction %v %v", ok, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenExisting(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if n, err := ro.AttributionUsageTotal(ctx); err != nil || n != 7 {
		t.Fatalf("restart usage %d %v", n, err)
	}
	found, err := ro.SearchAttributionTasks(ctx, "project", 10)
	if err != nil || len(found) != 0 {
		t.Fatalf("stale FTS %v %v", found, err)
	}
	found, err = ro.SearchAttributionTasks(ctx, "revised", 10)
	if err != nil || len(found) != 1 || found[0].Text != "" {
		t.Fatalf("private search %v %v", found, err)
	}
}
