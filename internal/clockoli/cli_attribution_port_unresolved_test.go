package clockoli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestTranslatePortDecisionsUnresolvedTaskIdentity(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	identity := "owner/project/task-slug"
	if !clockolitime.ValidTaskIdentity(identity) {
		t.Fatal("synthetic unresolved task identity invalid")
	}
	alias := runPreparationTaskAlias(identity)
	draft, _ := json.Marshal(map[string]any{"version": 4, "task_catalog": []any{map[string]any{"id": alias, "url": identity}}, "cases": []any{map[string]any{"case_id": "A1", "task_options": []string{alias}}}})
	trace, _ := json.Marshal(map[string]any{"version": 4, "offers": map[string]any{"A1": map[string]any{alias: map[string]any{"status": "model_candidate"}}}, "deterministic": []any{}})
	taskID := store.ScopedID("task", identity)
	sourceID := store.ScopedID("source", "synthetic")
	input := PortDecisionTranslation{Draft: draft, Trace: trace, Results: []attributionprovider.BatchDecision{{ID: "A1", SelectedTaskIDs: []string{alias}, Confidence: "high", ReasonCode: "direct_instruction"}}, Tasks: map[string]PortTaskEvidence{alias: {URL: identity, TaskID: taskID, Revision: 1}}, Evidence: map[string]PortActivityEvidence{"A1": {ID: store.ScopedID("observation", "synthetic"), SourceID: sourceID, Cursor: activitystore.CursorState{Generation: 1, Status: "complete", Fingerprint: store.ScopedID("fingerprint", "synthetic")}}}, ScopeID: store.ScopedID("scope", "synthetic"), ScopeRevision: 1, ModelID: "synthetic", PromptVersion: "v4", AlgorithmVersion: "port-v4", BatchContextID: store.ScopedID("batch", "synthetic"), InvocationID: store.ScopedID("invocation", "synthetic")}
	rows, err := TranslatePortDecisions(store, input)
	if err != nil || len(rows) != 1 || rows[0].TaskID != taskID || rows[0].Outcome != "linked" {
		t.Fatalf("validated unresolved identity rejected: rows=%d err=%v", len(rows), err)
	}
	// The complete local time snapshot may contain unrelated tasks; only
	// retrieved offers and relevant relationships belong in the provider wire.
	unrelated := "owner/project/unrelated-task"
	unrelatedAlias := runPreparationTaskAlias(unrelated)
	input.Tasks[unrelatedAlias] = PortTaskEvidence{URL: unrelated, TaskID: store.ScopedID("task", unrelated), Revision: 1}
	rows, err = TranslatePortDecisions(store, input)
	if err != nil || len(rows) != 1 || rows[0].TaskID != taskID {
		t.Fatalf("unrelated local task missing from wire blocked publication: rows=%d err=%v", len(rows), err)
	}
	input.Tasks[alias] = PortTaskEvidence{URL: "different/identity/task", TaskID: taskID, Revision: 1}
	if _, err := TranslatePortDecisions(store, input); err == nil {
		t.Fatal("mismatched unresolved task identity accepted")
	}
}
