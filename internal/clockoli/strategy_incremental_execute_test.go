package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestStrategyIncrementalLateTaskAndUnchangedCycle(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(root, "native.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"session","timestamp":"2026-08-26T12:00:00Z","message":{"role":"user","content":"Prepare the release notes"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}); err != nil {
		t.Fatal(err)
	}
	source, err := store.SourceID("claude", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	evidence := store.ScopedID("observation", source, "0", "message", "user")
	events := []d.Event{{Agent: "claude", Root: "session", Session: "session", Evidence: evidence, At: at.UnixMilli(), Text: "Prepare the release notes"}}
	scope := activitystore.TimeImportScope{Destination: "local:fixture", StorageLogin: "alice", ActorKind: "human", ActorID: "github:123", CompleteIndexValidated: true}
	if err := store.ImportClockoliSnapshot(ctx, scope, clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete}); err != nil {
		t.Fatal(err)
	}
	scopeID := store.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	window := at.Add(-24 * time.Hour)
	runner := &inertStrategyRunner{}
	first, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, runner, events, nil, nil, window, at.Add(time.Minute), 2, 72*time.Hour)
	if err != nil || first.Awaiting != 1 || first.Calls != 0 || first.Published != 1 || runner.calls != 0 {
		t.Fatalf("no-task first pass: %+v %d %v", first, runner.calls, err)
	}
	if _, active, err := store.ReadReconciliationActiveEngine(ctx, scopeID, evidence); err != nil || active {
		t.Fatalf("pending case displaced existing matching engine: %t %v", active, err)
	}
	record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: scope.ActorKind, ActorID: scope.ActorID, TaskKind: "manual", TaskID: "work-entry", URL: "https://example.test/tasks/release", Title: "Release notes", StartUTC: at.Add(2 * time.Hour), EndUTC: at.Add(3 * time.Hour)}
	if err := store.ImportClockoliSnapshot(ctx, scope, clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}}); err != nil {
		t.Fatal(err)
	}
	key := runPreparationTaskAlias(record.URL)
	taskID := store.ScopedID("clockoli-time-task", scopeID, record.TaskKind, record.TaskID)
	if _, err := store.UpsertAttributionTask(ctx, activitystore.AttributionTask{ID: taskID, Text: "Release notes"}, 0); err != nil {
		t.Fatal(err)
	}
	records := []d.Record{{Key: key, Title: record.Title, Start: record.StartUTC.UnixMilli(), End: record.EndUTC.UnixMilli(), Known: at.Add(2 * time.Hour).UnixMilli()}}
	early, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, runner, events, records, map[string]string{key: taskID}, window, at.Add(3*time.Hour), 2, 72*time.Hour)
	if err != nil || early.Deferred != 1 || early.Calls != 0 || runner.calls != 0 {
		t.Fatalf("premature catalog review: %+v %d %v", early, runner.calls, err)
	}
	late, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, runner, events, records, map[string]string{key: taskID}, window, at.Add(73*time.Hour), 2, 72*time.Hour)
	if err != nil || late.Reviewed != 1 || late.Calls != 1 || late.Published != 1 || runner.calls != 1 {
		t.Fatalf("late task review: %+v %d %v", late, runner.calls, err)
	}
	steady, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, runner, events, records, map[string]string{key: taskID}, window, at.Add(74*time.Hour), 2, 72*time.Hour)
	if err != nil || steady.Reused != 1 || steady.Calls != 0 || runner.calls != 1 {
		t.Fatalf("unchanged cycle repeated inference: %+v %d %v", steady, runner.calls, err)
	}
	secondLine := `{"type":"user","sessionId":"session","timestamp":"` + at.Add(74*time.Hour).Format(time.RFC3339) + `","message":{"role":"user","content":"Continue the release work"}}` + "\n"
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	offset, err := f.Seek(0, 2)
	if err == nil {
		_, err = f.WriteString(secondLine)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}); err != nil {
		t.Fatal(err)
	}
	more := d.Event{Agent: "claude", Root: "session", Session: "session", Evidence: store.ScopedID("observation", source, fmt.Sprint(offset), "message", "user"), At: at.Add(74 * time.Hour).UnixMilli(), Text: "Continue the release work"}
	failed := &inertStrategyRunner{fail: ap.ErrFailed}
	_, err = strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, failed, append(events, more), records, map[string]string{key: taskID}, window, at.Add(75*time.Hour), 2, 72*time.Hour)
	if !errors.Is(err, ap.ErrFailed) || failed.calls != 1 {
		t.Fatalf("uncertain provider attempt: %d %v", failed.calls, err)
	}
	retry, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, failed, append(events, more), records, map[string]string{key: taskID}, window, at.Add(75*time.Hour+time.Minute), 2, 72*time.Hour)
	if err != nil || retry.Calls != 0 || retry.Deferred != 1 || failed.calls != 1 {
		t.Fatalf("uncertain attempt repeated: %+v %d %v", retry, failed.calls, err)
	}
}

func TestStrategyIncrementalSessionSwitchReturnAndUnrelated(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(root, "conversation.jsonl")
	at := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	texts := []string{"Build parser", "Fix the report", "Buy groceries", "Return to parser"}
	var raw []byte
	var offsets []int
	for i, message := range texts {
		offsets = append(offsets, len(raw))
		raw = append(raw, []byte(fmt.Sprintf(`{"type":"user","sessionId":"same","timestamp":%q,"message":{"role":"user","content":%q}}`+"\n", at.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), message))...)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}); err != nil {
		t.Fatal(err)
	}
	source, err := store.SourceID("claude", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	events := make([]d.Event, len(texts))
	for i := range events {
		events[i] = d.Event{Agent: "claude", Root: "same", Session: "same", Evidence: store.ScopedID("observation", source, fmt.Sprint(offsets[i]), "message", "user"), At: at.Add(time.Duration(i) * time.Minute).UnixMilli(), Text: texts[i]}
	}
	scope := activitystore.TimeImportScope{Destination: "local:fixture", StorageLogin: "alice", ActorKind: "human", ActorID: "github:123", CompleteIndexValidated: true}
	items := []clockolitime.Record{
		{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: scope.ActorKind, ActorID: scope.ActorID, TaskKind: "manual", TaskID: "parser", Title: "Build parser", StartUTC: at.Add(-time.Hour), EndUTC: at.Add(time.Hour), KnownMS: at.Add(-time.Hour).UnixMilli()},
		{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1ME", ActorKind: scope.ActorKind, ActorID: scope.ActorID, TaskKind: "manual", TaskID: "report", Title: "Fix report", StartUTC: at.Add(-time.Hour), EndUTC: at.Add(time.Hour), KnownMS: at.Add(-time.Hour).UnixMilli()},
	}
	snapshot := clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: items}
	if err := store.ImportClockoliSnapshot(ctx, scope, snapshot); err != nil {
		t.Fatal(err)
	}
	scopeID := store.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	records, taskIDs, err := strategyIncrementalCatalog(store, scopeID, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range taskIDs {
		if _, err := store.UpsertAttributionTask(ctx, activitystore.AttributionTask{ID: task, Text: "synthetic task"}, 0); err != nil {
			t.Fatal(err)
		}
	}
	runner := &inertStrategyRunner{response: []byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[{"first":"Q2","last":"Q2","owner":["T2"]},{"first":"Q3","last":"Q3","owner":"unrelated"}]}]}`)}
	first, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, runner, events, records, taskIDs, at.Add(-time.Hour), at.Add(5*time.Minute), 2, 72*time.Hour)
	if err != nil || first.Calls != 1 || first.Published != 4 {
		t.Fatalf("session switch: %+v %v", first, err)
	}
	if len(runner.prompts) != 1 || !bytes.Contains(runner.prompts[0], []byte("Buy groceries")) || !bytes.Contains(runner.prompts[0], []byte("Return to parser")) {
		t.Fatal("authorized personal context or task return was filtered before the inert provider")
	}
	check := func() {
		t.Helper()
		work, err := store.WorkSamples(ctx, scopeID, at.Add(-time.Hour).UnixMilli(), at.Add(time.Hour).UnixMilli())
		if err != nil || len(work) != 3 {
			t.Fatalf("work ownership: %d %v", len(work), err)
		}
		counts := map[string]int{}
		for _, sample := range work {
			if len(sample.Tasks) != 1 {
				t.Fatalf("unexpected task sharing: %+v", sample)
			}
			counts[sample.Tasks[0]]++
		}
		if counts[taskIDs[records[0].Key]] != 2 || counts[taskIDs[records[1].Key]] != 1 {
			t.Fatalf("switch, return or personal exclusion lost: %+v", counts)
		}
	}
	check()
	steady, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, runner, events, records, taskIDs, at.Add(-time.Hour), at.Add(6*time.Minute), 2, 72*time.Hour)
	if err != nil || steady.Calls != 0 || runner.calls != 1 {
		t.Fatalf("unchanged decision repeated: %+v %d %v", steady, runner.calls, err)
	}
	check()
	changedModel := &inertStrategyRunner{response: runner.response}
	updated, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model-v2", root, changedModel, events, records, taskIDs, at.Add(-time.Hour), at.Add(7*time.Minute), 2, 72*time.Hour)
	if err != nil || updated.Calls != 1 || updated.Published != 4 {
		t.Fatalf("model revision: %+v %v", updated, err)
	}
	check() // The newly active engine must not globally double-count.
}

func TestStrategyRepairsMissingDecisionRowsFromOriginalReceipt(t *testing.T) {
	f := newManualStrategyFixture(t)
	runner := &inertStrategyRunner{}
	first, err := f.run("inert", runner)
	if err != nil || first.Published != 2 || runner.calls != 1 {
		t.Fatalf("first: %+v %v", first, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.root, "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM reconciliation_decisions WHERE evidence_id=?", f.events[0].Evidence); err != nil {
		t.Fatal(err)
	}
	prior, found, err := f.store.ReadReconciliationCaseSnapshot(f.ctx, f.scope, f.events[0].Evidence, "strategy-d", "inert", "session-d")
	if err != nil || !found || !prior.MissingDecisions {
		t.Fatalf("lost envelope was not diagnosed: %+v %v", prior, err)
	}
	f.records[0].Title = "Updated title after the original provider call"

	got, err := f.run("inert", runner)
	if err != nil || got.RepairDeferred != 0 || got.Published != 1 || got.Calls != 0 || runner.calls != 1 {
		t.Fatalf("repair reran inference or missed a case: %+v %v", got, err)
	}
	after, _, err := f.store.ReadReconciliationCaseSnapshot(f.ctx, f.scope, f.events[0].Evidence, "strategy-d", "inert", "session-d")
	if err != nil || after.MissingDecisions || after.PacketContextID != prior.PacketContextID {
		t.Fatalf("provenance changed: %+v %v", after, err)
	}
	got, err = f.run("inert", runner)
	if err != nil || got.Calls != 0 || got.Published != 0 || got.Reused+got.Deferred != 2 {
		t.Fatalf("replay not idempotent: %+v %v", got, err)
	}
}

type failAfterFirstStrategyPacket struct {
	first inertStrategyRunner
	calls int
}

func (r *failAfterFirstStrategyPacket) RunStructured(ctx context.Context, req ap.BatchRequest, schema []byte) (ap.StructuredResult, error) {
	r.calls++
	if r.calls == 1 {
		return r.first.RunStructured(ctx, req, schema)
	}
	return ap.StructuredResult{}, errors.New("injected temporary provider failure")
}

func TestStrategyCommitsSuccessfulPacketBeforeProviderFailure(t *testing.T) {
	f := newManualStrategyFixture(t)
	events := append([]d.Event(nil), f.events...)
	for i := range events {
		events[i].Root = fmt.Sprintf("independent%d", i)
		events[i].Text = strings.Repeat(fmt.Sprintf("Requirement %d. ", i), 31000)
	}
	runner := &failAfterFirstStrategyPacket{}
	got, err := strategyExecuteIncremental(f.ctx, f.store, f.scope, "inert", f.root, runner,
		events, f.records, f.taskIDs, f.at.Add(-time.Hour), f.asOf, 0, 72*time.Hour)
	if err == nil || got.Calls != 2 || got.Published != 1 {
		t.Fatalf("first packet did not survive the later failure: %+v %v", got, err)
	}
	replay, err := strategyExecuteIncremental(f.ctx, f.store, f.scope, "inert", f.root, runner,
		events, f.records, f.taskIDs, f.at.Add(-time.Hour), f.asOf, 0, 72*time.Hour)
	if err != nil || replay.Calls != 0 || replay.Reused != 1 || replay.Deferred != 1 || runner.calls != 2 {
		t.Fatalf("uncertain attempt retried or prior work lost: %+v %v", replay, err)
	}
}
