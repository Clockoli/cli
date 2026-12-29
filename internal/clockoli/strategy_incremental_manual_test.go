package clockoli

import (
	"context"
	"fmt"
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

type manualStrategyFixture struct {
	ctx                           context.Context
	store                         *activitystore.Store
	root, scope, task, manualTask string
	events                        []d.Event
	records                       []d.Record
	taskIDs                       map[string]string
	at, asOf                      time.Time
}

func newManualStrategyFixture(t *testing.T) manualStrategyFixture {
	t.Helper()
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
	t.Cleanup(func() { store.Close() })
	at := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(root, "native.jsonl")
	texts := []string{"Implement the release", "Continue and test"}
	var raw []byte
	var offsets []int
	for i, text := range texts {
		offsets = append(offsets, len(raw))
		raw = append(raw, fmt.Sprintf(`{"type":"user","sessionId":"native","timestamp":%q,"message":{"role":"user","content":%q}}`+"\n", at.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), text)...)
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
	events := make([]d.Event, 2)
	for i, text := range texts {
		events[i] = d.Event{Agent: "claude", Root: "native", Session: "native", Evidence: store.ScopedID("observation", source, fmt.Sprint(offsets[i]), "message", "user"), At: at.Add(time.Duration(i) * time.Minute).UnixMilli(), Ordinal: int64(offsets[i]), Text: text}
	}
	scope := activitystore.TimeImportScope{Destination: "local:fixture", StorageLogin: "alice", ActorKind: "human", ActorID: "github:123", CompleteIndexValidated: true}
	record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: scope.ActorKind, ActorID: scope.ActorID, TaskKind: "manual", TaskID: "release", Title: "Release work", URL: "https://example.test/release", StartUTC: at.Add(-time.Hour), EndUTC: at.Add(time.Hour), KnownMS: at.Add(-time.Hour).UnixMilli()}
	snapshot := clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}}
	if err := store.ImportClockoliSnapshot(ctx, scope, snapshot); err != nil {
		t.Fatal(err)
	}
	scopeID := store.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	records, taskIDs, err := strategyIncrementalCatalog(store, scopeID, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	task := taskIDs[records[0].Key]
	if _, err := store.UpsertAttributionTask(ctx, activitystore.AttributionTask{ID: task, Text: "Release work"}, 0); err != nil {
		t.Fatal(err)
	}
	manualDestination := "local:manual-fixture"
	_, err = store.ImportTime(ctx, manualDestination, scope.ActorKind, scope.ActorID, []activitystore.TimeEntryInput{{RecordID: "manual-entry", TaskKind: "manual", TaskID: "release", TaskURL: "https://example.test/release", UpdatedAt: at.Format(time.RFC3339), StartMS: at.Add(-time.Hour).UnixMilli(), EndMS: at.Add(time.Hour).UnixMilli()}}, true)
	if err != nil {
		t.Fatal(err)
	}
	manualTask := store.ScopedID("time-task", manualDestination, "manual", "release")
	return manualStrategyFixture{ctx, store, root, scopeID, task, manualTask, events, records, taskIDs, at, at.Add(5 * time.Minute)}
}

func (f manualStrategyFixture) run(model string, runner *inertStrategyRunner) (strategyIncrementalSummary, error) {
	return strategyExecuteIncremental(f.ctx, f.store, f.scope, model, f.root, runner, f.events, f.records, f.taskIDs, f.at.Add(-time.Hour), f.asOf, 2, 72*time.Hour)
}

func (f manualStrategyFixture) overrideIndex(t *testing.T, index int) {
	t.Helper()
	decisions, _, err := f.store.ListReconciliationDecisions(f.ctx, f.scope, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, decision := range decisions {
		if decision.EvidenceID == f.events[index].Evidence {
			if err := f.store.SetAttributionCandidateOverride(f.ctx, decision.ContextID, decision.CandidateID, decision.TaskID); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("no case to override")
}

func TestStrategyIncrementalManualProtection(t *testing.T) {
	for _, kind := range []string{"manual_decisions", "attribution_overrides"} {
		for _, timing := range []string{"before", "during", "all"} {
			t.Run(kind+"/"+timing, func(t *testing.T) {
				f := newManualStrategyFixture(t)
				model := "synthetic-model"
				protect := func(index int) {
					t.Helper()
					if kind == "manual_decisions" {
						if err := f.store.DecideTime(f.ctx, f.events[index].Evidence, f.manualTask, "confirm"); err != nil {
							t.Fatal(err)
						}
					} else {
						f.overrideIndex(t, index)
					}
				}
				if kind == "attribution_overrides" {
					seed := &inertStrategyRunner{}
					if got, err := f.run(model, seed); err != nil || got.Published != 2 {
						t.Fatalf("seed: %+v %v", got, err)
					}
					f.records[0].Description = "Revised release requirements"
					f.asOf = f.at.Add(73 * time.Hour)
				}
				if timing == "before" || timing == "all" {
					protect(0)
				}
				if timing == "all" {
					protect(1)
				}
				runner := &inertStrategyRunner{}
				if timing == "during" {
					runner.beforeReturn = func() { protect(0) }
				}
				got, err := f.run(model, runner)
				if err != nil {
					t.Fatalf("mixed manual publication: %+v %v", got, err)
				}
				wantCalls, wantPublished := 1, 1
				if timing == "all" {
					wantCalls, wantPublished = 0, 0
				}
				if got.Calls != wantCalls || got.Published != wantPublished || runner.calls != wantCalls {
					t.Fatalf("manual selection/publication: %+v runner=%d", got, runner.calls)
				}
				work, err := f.store.WorkSamples(f.ctx, f.scope, f.at.Add(-time.Hour).UnixMilli(), f.at.Add(time.Hour).UnixMilli())
				if err != nil {
					t.Fatal(err)
				}
				if timing != "all" && len(work) == 0 {
					t.Fatal("unprotected work disappeared")
				}
				for i := range f.events {
					manual, err := f.store.ReconciliationManualProtected(f.ctx, f.scope, f.events[i].Evidence)
					if err != nil || manual != (i == 0 || timing == "all") {
						t.Fatalf("manual protection %d: %t %v", i, manual, err)
					}
				}
				restart := &inertStrategyRunner{}
				again, err := f.run(model, restart)
				if err != nil || again.Calls != 0 || restart.calls != 0 {
					t.Fatalf("restart repeated inference: %+v %v", again, err)
				}
			})
		}
	}
}

func TestStrategyIncrementalManualCorrectionAfterSavedResponse(t *testing.T) {
	for _, kind := range []string{"manual_decisions", "attribution_overrides"} {
		t.Run(kind, func(t *testing.T) {
			f := newManualStrategyFixture(t)
			model := "synthetic-model"
			if kind == "attribution_overrides" {
				seed := &inertStrategyRunner{}
				if got, err := f.run(model, seed); err != nil || got.Published != 2 {
					t.Fatalf("seed: %+v %v", got, err)
				}
				f.records[0].Description = "Revised release requirements"
				f.asOf = f.at.Add(73 * time.Hour)
			}
			selection, err := strategySelectCases(f.ctx, f.store, f.scope, model, f.events, f.records, f.taskIDs, f.at.Add(-time.Hour).UnixMilli(), f.asOf.UnixMilli(), 2, (72 * time.Hour).Milliseconds())
			if err != nil || len(selection.Selected) != 2 {
				t.Fatalf("selection: %+v %v", selection, err)
			}
			plan, err := d.PrepareIncremental(f.events, f.records, selection.Selected, f.at.Add(-time.Hour).UnixMilli(), f.asOf.UnixMilli(), 2)
			if err != nil || len(plan.Packets) != 1 {
				t.Fatalf("packet: %+v %v", plan, err)
			}
			runner := &inertStrategyRunner{}
			if _, err := strategyRunPacket(f.ctx, runner, model, f.root, plan.Packets[0], plan.Events, selection); err != nil || runner.calls != 1 {
				t.Fatalf("saved response: %d %v", runner.calls, err)
			}
			if kind == "manual_decisions" {
				if err := f.store.DecideTime(f.ctx, f.events[0].Evidence, f.manualTask, "confirm"); err != nil {
					t.Fatal(err)
				}
			} else {
				f.overrideIndex(t, 0)
			}
			// Simulate a restart after the response receipt was fsynced, before any set
			// was published. Only the still admissible case may recover and publish.
			restarted := &inertStrategyRunner{}
			got, err := f.run(model, restarted)
			if err != nil || got.Calls != 0 || got.Published != 1 || restarted.calls != 0 {
				t.Fatalf("receipt recovery: %+v calls=%d %v", got, restarted.calls, err)
			}
			first, found, err := f.store.ReadReconciliationCaseSnapshot(f.ctx, f.scope, f.events[0].Evidence, "strategy-d", model, "session-d")
			if err != nil || (kind == "manual_decisions" && found) || (kind == "attribution_overrides" && (!found || first.Version != 1 || first.State != "assigned")) {
				t.Fatalf("manual case was overwritten: %+v %t %v", first, found, err)
			}
			second, found, err := f.store.ReadReconciliationCaseSnapshot(f.ctx, f.scope, f.events[1].Evidence, "strategy-d", model, "session-d")
			if err != nil || !found || second.State != "assigned" {
				t.Fatalf("ordinary case was lost: %+v %t %v", second, found, err)
			}
			usage, err := f.store.AttributionUsageTotal(f.ctx)
			wantUsage := int64(15)
			if kind == "attribution_overrides" {
				wantUsage = 30
			}
			if err != nil || usage != wantUsage {
				t.Fatalf("saved invocation usage: %d %v", usage, err)
			}
			again, err := f.run(model, restarted)
			if err != nil || again.Calls != 0 || restarted.calls != 0 {
				t.Fatalf("restart repeated inference: %+v %v", again, err)
			}
			usageAgain, err := f.store.AttributionUsageTotal(f.ctx)
			if err != nil || usageAgain != usage {
				t.Fatalf("usage duplicated: %d -> %d %v", usage, usageAgain, err)
			}
		})
	}
}
