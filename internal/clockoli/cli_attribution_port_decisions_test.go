package clockoli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestTranslatePortDecisionsMultiTaskAbstainAndOverride(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: dir, DBPath: filepath.Join(dir, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	urls := []string{"https://github.com/acme/foo/issues/1", "https://github.com/acme/foo/issues/2", "https://github.com/acme/foo/issues/3"}
	tasks := map[string]PortTaskEvidence{}
	for _, url := range urls {
		tasks[runPreparationTaskAlias(url)] = PortTaskEvidence{URL: url, TaskID: store.ScopedID("task", url), Revision: 1}
	}
	a, b, c := runPreparationTaskAlias(urls[0]), runPreparationTaskAlias(urls[1]), runPreparationTaskAlias(urls[2])
	draft, _ := json.Marshal(map[string]any{"version": 4, "task_catalog": []any{map[string]any{"id": a, "url": urls[0]}, map[string]any{"id": b, "url": urls[1]}, map[string]any{"id": c, "url": urls[2]}}, "cases": []any{map[string]any{"case_id": "A1", "task_options": []string{a, b}}, map[string]any{"case_id": "A2", "task_options": []string{b}}}})
	trace, _ := json.Marshal(map[string]any{"version": 4, "offers": map[string]any{"A1": map[string]any{a: map[string]any{"status": "model_candidate"}, b: map[string]any{"status": "model_candidate"}, c: map[string]any{"status": "deterministic"}}, "A2": map[string]any{b: map[string]any{"status": "model_candidate"}}}, "deterministic": []any{map[string]any{"activity_alias": "A1", "task_id": c, "kind": "direct_implementation"}}})
	source := store.ScopedID("source", "synthetic")
	cursor := activitystore.CursorState{Generation: 1, Status: "complete", Fingerprint: store.ScopedID("fingerprint", "synthetic")}
	input := PortDecisionTranslation{Draft: draft, Trace: trace, Results: []attributionprovider.BatchDecision{{ID: "A1", SelectedTaskIDs: []string{a, b}, Confidence: "high", ReasonCode: "direct_instruction"}, {ID: "A2", SelectedTaskIDs: []string{}, Confidence: "abstain", ReasonCode: "insufficient"}}, Tasks: tasks, Evidence: map[string]PortActivityEvidence{"A1": {ID: store.ScopedID("observation", "one"), SourceID: source, Cursor: cursor}, "A2": {ID: store.ScopedID("observation", "two"), SourceID: source, Cursor: cursor}}, ScopeID: store.ScopedID("scope", "synthetic"), ScopeRevision: 1, ModelID: "synthetic", PromptVersion: "v4", AlgorithmVersion: "port-v4", BatchContextID: store.ScopedID("batch", "synthetic"), InvocationID: store.ScopedID("invocation", "synthetic"), Overrides: map[string]map[string]bool{"A1": {b: false}}}
	rows, err := TranslatePortDecisions(store, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("rows=%d", len(rows))
	}
	got := map[string]activitystore.ReconciliationDecision{}
	for _, row := range rows {
		got[row.EvidenceID+row.TaskID] = row
	}
	one := input.Evidence["A1"].ID
	two := input.Evidence["A2"].ID
	for _, alias := range []string{a, c} {
		r := got[one+tasks[alias].TaskID]
		if r.Outcome != "linked" || len(r.Links) != 1 || r.Links[0] != tasks[alias].TaskID {
			t.Fatalf("linked row failed: outcome=%s links=%d", r.Outcome, len(r.Links))
		}
	}
	if r := got[one+tasks[b].TaskID]; r.Outcome != "abstained" || len(r.Links) != 0 || r.InvocationID != "" {
		t.Fatal("candidate override not applied")
	}
	if got[one+tasks[a].TaskID].InvocationID != input.InvocationID || got[one+tasks[c].TaskID].InvocationID != "" || got[two+tasks[b].TaskID].InvocationID != input.InvocationID {
		t.Fatal("invocation attribution leaked to deterministic or override row")
	}
	if r := got[two+tasks[b].TaskID]; r.Outcome != "abstained" {
		t.Fatal("second case inherited first override")
	}
	again, err := TranslatePortDecisions(store, input)
	if err != nil || len(again) != len(rows) {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].ID != again[i].ID {
			t.Fatal("unstable decision ID")
		}
	}
	input.Evidence["A2"] = PortActivityEvidence{}
	if _, err := TranslatePortDecisions(store, input); err == nil {
		t.Fatal("missing evidence accepted")
	}
	input.Evidence["A2"] = PortActivityEvidence{ID: two, SourceID: source, Cursor: cursor}
	input.Tasks[a] = PortTaskEvidence{URL: urls[1], TaskID: tasks[a].TaskID, Revision: 1}
	if _, err := TranslatePortDecisions(store, input); err == nil {
		t.Fatal("canonical URL alias mismatch accepted")
	}
	input.Tasks[a] = PortTaskEvidence{URL: urls[0], TaskID: tasks[a].TaskID, Revision: 1}
	input.Overrides["A2"] = map[string]bool{b: true}
	confirmed, err := TranslatePortDecisions(store, input)
	if err != nil || confirmed[len(confirmed)-1].Outcome != "linked" || len(confirmed[len(confirmed)-1].Links) != 1 {
		t.Fatal("candidate-scoped confirmation failed")
	}
	input.Overrides["A2"] = map[string]bool{a: true}
	if _, err := TranslatePortDecisions(store, input); err == nil {
		t.Fatal("override for unoffered candidate accepted")
	}
	input.Overrides = nil
	input.Results = nil
	input.Draft, _ = json.Marshal(map[string]any{"version": 4, "task_catalog": []any{map[string]any{"id": c, "url": urls[2]}}, "cases": []any{}})
	input.Trace, _ = json.Marshal(map[string]any{"version": 4, "offers": map[string]any{"A1": map[string]any{c: map[string]any{"status": "deterministic"}}}, "deterministic": []any{map[string]any{"activity_alias": "A1", "task_id": c, "kind": "direct_implementation"}}})
	input.Tasks = map[string]PortTaskEvidence{c: tasks[c]}
	input.InvocationID = ""
	bypass, err := TranslatePortDecisions(store, input)
	if err != nil || len(bypass) != 1 || bypass[0].Outcome != "linked" || bypass[0].InvocationID != "" {
		t.Fatal("fully deterministic bypass failed")
	}
}
