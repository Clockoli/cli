package clockoli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestTranslatePortDecisionsNoOffersIsCompleteEmptySet(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	url := "https://github.com/acme/project/issues/1"
	alias := runPreparationTaskAlias(url)
	draft, _ := json.Marshal(map[string]any{"version": 4, "task_catalog": []any{map[string]any{"id": alias, "url": url}}, "cases": []any{}})
	trace, _ := json.Marshal(map[string]any{"version": 4, "offers": map[string]any{}, "deterministic": []any{}})
	input := PortDecisionTranslation{Draft: draft, Trace: trace, Tasks: map[string]PortTaskEvidence{alias: {URL: url, TaskID: store.ScopedID("task", url), Revision: 1}}, Evidence: map[string]PortActivityEvidence{}, ScopeID: store.ScopedID("scope", "test"), ScopeRevision: 1, ModelID: "synthetic-test", PromptVersion: portPromptVersion, AlgorithmVersion: "python-port-v4", BatchContextID: store.ScopedID("batch", "test")}
	rows, err := TranslatePortDecisions(store, input)
	if err != nil || len(rows) != 0 {
		t.Fatalf("complete empty offers rejected: rows=%d err=%v", len(rows), err)
	}
	input.Trace, _ = json.Marshal(map[string]any{"version": 4, "offers": map[string]any{"A1": map[string]any{}}, "deterministic": []any{}})
	if _, err := TranslatePortDecisions(store, input); err == nil {
		t.Fatal("empty offer with unresolved evidence accepted")
	}
}
