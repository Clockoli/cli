package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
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
}
