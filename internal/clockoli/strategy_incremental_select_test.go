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

func TestStrategyCaseSelectionStableAcrossBatchesAndReview(t *testing.T) {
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
	path := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"abc","timestamp":"2026-08-26T12:00:00Z","message":{"role":"user","content":"Implement the feature"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}); err != nil {
		t.Fatal(err)
	}
	source, err := store.SourceID("claude", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	evidence := store.ScopedID("observation", source, "0", "message", "user")
	ob, found, err := store.ReconciliationObservationByID(ctx, evidence)
	if err != nil || !found {
		t.Fatalf("observation: %t %v", found, err)
	}
	scope := activitystore.TimeImportScope{Destination: "local:fixture", StorageLogin: "alice", ActorKind: "human", ActorID: "github:123", CompleteIndexValidated: true}
	record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: scope.ActorKind, ActorID: scope.ActorID, TaskKind: "manual", TaskID: "task-1", URL: "https://example.test/tasks/1", Title: "Feature", StartUTC: time.UnixMilli(1000).UTC(), EndUTC: time.UnixMilli(10_000).UTC()}
	if err := store.ImportClockoliSnapshot(ctx, scope, clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}}); err != nil {
		t.Fatal(err)
	}
	scopeID := store.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	e1 := d.Event{Agent: "claude", Root: "abc", Session: "abc", Evidence: evidence, At: 2000, Text: "Implement the feature"}
	e2 := d.Event{Agent: "claude", Root: "abc", Session: "abc", Evidence: store.ScopedID("other-observation", "two"), At: 2500, Text: "Continue"}
	r := d.Record{Key: "task-1", Title: "Feature", Start: 1000, End: 10_000}
	selectAt := func(events []d.Event, records []d.Record, start, now, delay int64) strategyCaseSelection {
		t.Helper()
		got, e := strategySelectCases(ctx, store, scopeID, "test-model", events, records, start, now, 2, delay)
		if e != nil {
			t.Fatal(e)
		}
		return got
	}
	initial := selectAt([]d.Event{e1}, []d.Record{r}, 0, 3000, 72*60*60*1000)
	if initial.New != 1 || !initial.Selected[evidence] {
		t.Fatalf("new instruction: %+v", initial)
	}
	set := activitystore.ReconciliationCandidateSet{ScopeID: scopeID, EvidenceID: evidence, AlgorithmVersion: "strategy-d", ModelID: "test-model", PromptVersion: "session-d", CandidateSetID: store.ScopedID("test-set", evidence), ContextID: store.ScopedID("packet-context", "first"), CaseContextID: initial.ContextIDs[evidence], InstructionDigest: initial.InstructionDigests[evidence], SourceID: ob.SourceID, SourceCursor: ob.SourceCursor, ScopeRevision: 1, SemanticState: "awaiting_task"}
	if err := store.PublishReconciliationCandidateSet(ctx, set); err != nil {
		t.Fatal(err)
	}
	unchanged := selectAt([]d.Event{e1}, []d.Record{r}, 0, 3000, 72*60*60*1000)
	if unchanged.Reused != 1 || len(unchanged.Selected) != 0 {
		t.Fatalf("unchanged reselected: %+v", unchanged)
	}
	// The invocation packet may be regrouped without changing the native case.
	set.ExpectedVersion = 1
	set.ContextID = store.ScopedID("packet-context", "repacked")
	if err := store.PublishReconciliationCandidateSet(ctx, set); err != nil {
		t.Fatal(err)
	}
	repacked := selectAt([]d.Event{e1}, []d.Record{r}, 0, 3000, 72*60*60*1000)
	if repacked.Reused != 1 || len(repacked.Selected) != 0 {
		t.Fatalf("packet-local numbering invalidated native case: %+v", repacked)
	}
	appended := selectAt([]d.Event{e1, e2}, []d.Record{r}, 0, 3000, 72*60*60*1000)
	if appended.New != 1 || appended.Reused != 1 || !appended.Selected[e2.Evidence] || appended.Selected[evidence] {
		t.Fatalf("append reselected old evidence: %+v", appended)
	}
	if appended.InstructionDigests[evidence] == appended.InstructionDigests[e2.Evidence] {
		t.Fatal("distinct instructions collided")
	}
	changed := r
	changed.Title = "Revised feature"
	beforeReview := selectAt([]d.Event{e1}, []d.Record{changed}, 0, 3000, 72*60*60*1000)
	if beforeReview.Deferred != 1 || len(beforeReview.Selected) != 0 {
		t.Fatalf("early catalog review: %+v", beforeReview)
	}
	afterReview := selectAt([]d.Event{e1}, []d.Record{changed}, 0, 3000+72*60*60*1000, 72*60*60*1000)
	if afterReview.Reviewed != 1 || !afterReview.Selected[evidence] {
		t.Fatalf("late catalog review: %+v", afterReview)
	}
	outside := selectAt([]d.Event{e1, e2}, []d.Record{r}, 2200, 3000, 0)
	if outside.Selected[evidence] || !outside.Selected[e2.Evidence] {
		t.Fatalf("old context returned as work: %+v", outside)
	}
}
