package clockoli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestStrategyIncrementalProjectionJoinsCollectedClaude(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(root, "session.jsonl")
	body := `{"type":"user","sessionId":"abc","timestamp":"2026-08-26T12:00:00Z","message":{"role":"user","content":[{"type":"text","text":"Review the release"},{"type":"text","text":"and run tests"}]}}` + "\n"
	if err = os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	if _, err = activitycollect.Collect(ctx, store, source); err != nil {
		t.Fatal(err)
	}
	inventory := map[string]attributionsource.Entry{"C1": {Agent: "claude", SourcePath: path, NativeSessionID: "abc"}}
	extracted, err := attributionsource.Extract(ctx, attributionsource.ExtractConfig{Sources: inventory, IdentityKey: []byte(strings.Repeat("k", 32)), CohortStartUTC: "2026-08-25T00:00:00.000Z", CutoffUTC: "2026-08-27T00:00:00.000Z"})
	if err != nil {
		t.Fatal(err)
	}
	events, err := strategyIncrementalEvents(ctx, store, extracted, inventory, time.Date(2026, 8, 25, 0, 0, 0, 0, time.UTC), time.Date(2026, 8, 27, 0, 0, 0, 0, time.UTC))
	if err != nil || len(events) != 1 || events[0].Root != "abc" || !strings.Contains(events[0].Text, "run tests") {
		t.Fatalf("collected native join: %+v, %v", events, err)
	}
}

func TestStrategyIncrementalProjectionNativeOrderAcrossAppend(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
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
			at := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
			texts := []string{"Implement the release task", "Continue"}
			for i := 2; i < 14; i++ {
				texts = append(texts, fmt.Sprintf("Follow up %02d", i))
			}
			var raw []byte
			if agent == "codex" {
				raw = append(raw, []byte(`{"type":"session_meta","timestamp":"2026-08-26T12:00:00Z","payload":{"id":"native"}}`+"\n")...)
			}
			appendLines := func(from, to int) {
				t.Helper()
				for i := from; i < to; i++ {
					var line string
					if agent == "claude" {
						line = fmt.Sprintf(`{"type":"user","sessionId":"native","timestamp":%q,"message":{"role":"user","content":%q}}`+"\n", at.Format(time.RFC3339), texts[i])
					} else {
						line = fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n", at.Format(time.RFC3339), texts[i])
					}
					raw = append(raw, line...)
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: agent, Type: "jsonl", Path: path}); err != nil {
					t.Fatal(err)
				}
			}
			project := func() []d.Event {
				t.Helper()
				sourceID, err := store.SourceID(agent, "jsonl", path)
				if err != nil {
					t.Fatal(err)
				}
				cursor, ok, err := store.Cursor(ctx, sourceID)
				if err != nil || !ok {
					t.Fatalf("committed cursor: %t %v", ok, err)
				}
				prefix := ai.NewCommittedJSONL(path, ai.ClockoliJSONLCursor{Offset: cursor.Offset, SourceSize: cursor.SourceSize, PrefixSHA256: cursor.Fingerprint, SourceID: cursor.SourceIdentity})
				inventory := map[string]attributionsource.Entry{"fixture": {Agent: agent, SourcePath: path, Prefix: prefix}}
				extracted, err := attributionsource.Extract(ctx, attributionsource.ExtractConfig{Sources: inventory, IdentityKey: []byte(strings.Repeat("k", 32)), CohortStartUTC: "2026-08-25T00:00:00.000Z", CutoffUTC: "2026-08-27T00:00:00.000Z"})
				if err != nil {
					t.Fatal(err)
				}
				events, err := strategyIncrementalEvents(ctx, store, extracted, inventory, at.Add(-time.Hour), at.Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				return events
			}
			check := func(events []d.Event, selected map[string]bool, wantFrom int) {
				t.Helper()
				plan, err := d.PrepareIncremental(events, []d.Record{{Key: "release", Title: "Release task", Start: at.Add(-time.Hour).UnixMilli(), End: at.Add(time.Hour).UnixMilli()}}, selected, at.Add(-time.Hour).UnixMilli(), at.Add(time.Hour).UnixMilli(), 20)
				if err != nil || len(plan.Packets) != 1 {
					t.Fatalf("prepare: %v packets=%d", err, len(plan.Packets))
				}
				var evaluate, context []string
				for _, s := range plan.Packets[0].Sessions {
					for _, q := range s.Evaluate {
						evaluate = append(evaluate, q.Text)
					}
					for _, h := range s.Context {
						context = append(context, h.Text)
					}
				}
				if len(evaluate) != len(texts)-wantFrom {
					t.Fatalf("evaluate count=%d", len(evaluate))
				}
				for i, got := range evaluate {
					if got != texts[wantFrom+i] {
						t.Fatalf("evaluate order at %d: %q want %q", i, got, texts[wantFrom+i])
					}
				}
				if wantFrom > 0 {
					if len(context) != wantFrom {
						t.Fatalf("context count=%d", len(context))
					}
					for i, got := range context {
						if got != texts[i] {
							t.Fatalf("context order at %d: %q want %q", i, got, texts[i])
						}
					}
				}
			}
			appendLines(0, 12)
			first := project()
			if len(first) != 12 {
				t.Fatalf("first projection: %d", len(first))
			}
			selected := map[string]bool{}
			for _, e := range first {
				selected[e.Evidence] = true
			}
			// Only the first twelve texts exist at this point.
			all := texts
			texts = texts[:12]
			check(first, selected, 0)
			scope := activitystore.TimeImportScope{Destination: "local:order-fixture", StorageLogin: "alice", ActorKind: "human", ActorID: "github:123", CompleteIndexValidated: true}
			record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: scope.ActorKind, ActorID: scope.ActorID, TaskKind: "manual", TaskID: "release", Title: "Release task", URL: "https://example.test/release", StartUTC: at.Add(-time.Hour), EndUTC: at.Add(time.Hour), KnownMS: at.Add(-time.Hour).UnixMilli()}
			snapshot := clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}}
			if err := store.ImportClockoliSnapshot(ctx, scope, snapshot); err != nil {
				t.Fatal(err)
			}
			scopeID := store.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
			records, taskIDs, err := strategyIncrementalCatalog(store, scopeID, snapshot)
			if err != nil {
				t.Fatal(err)
			}
			for _, task := range taskIDs {
				if _, err := store.UpsertAttributionTask(ctx, activitystore.AttributionTask{ID: task, Text: "Release task"}, 0); err != nil {
					t.Fatal(err)
				}
			}
			runner := &inertStrategyRunner{}
			firstPass, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, runner, first, records, taskIDs, at.Add(-time.Hour), at.Add(time.Hour), 20, 72*time.Hour)
			if err != nil || firstPass.Calls != 1 || firstPass.Published != 12 {
				t.Fatalf("initial assignments: %+v %v", firstPass, err)
			}
			versions := make(map[string]int64, len(first))
			for _, e := range first {
				state, found, err := store.ReadReconciliationCaseSnapshot(ctx, scopeID, e.Evidence, "strategy-d", "synthetic-model", "session-d")
				if err != nil || !found || state.State != "assigned" {
					t.Fatalf("first assignment: %+v %t %v", state, found, err)
				}
				versions[e.Evidence] = state.Version
			}
			texts = all
			appendLines(12, 14)
			second := project()
			if len(second) != 14 {
				t.Fatalf("second projection: %d", len(second))
			}
			for i := range first {
				if first[i].Evidence != second[i].Evidence || first[i].Ordinal != second[i].Ordinal {
					t.Fatalf("old native identity changed at %d", i)
				}
			}
			selected = map[string]bool{second[12].Evidence: true, second[13].Evidence: true}
			check(second, selected, 12)
			secondPass, err := strategyExecuteIncremental(ctx, store, scopeID, "synthetic-model", root, runner, second, records, taskIDs, at.Add(-time.Hour), at.Add(time.Hour), 20, 72*time.Hour)
			if err != nil || secondPass.Calls != 1 || secondPass.Reused != 12 || secondPass.Published != 2 || runner.calls != 2 {
				t.Fatalf("append reclassified old cases: %+v calls=%d %v", secondPass, runner.calls, err)
			}
			for _, e := range first {
				state, found, err := store.ReadReconciliationCaseSnapshot(ctx, scopeID, e.Evidence, "strategy-d", "synthetic-model", "session-d")
				if err != nil || !found || state.Version != versions[e.Evidence] || state.State != "assigned" {
					t.Fatalf("old assignment changed: %+v %t %v", state, found, err)
				}
			}
		})
	}
}
