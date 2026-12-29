package clockoli

import (
	"encoding/json"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

// The subset provider wire retains the entire catalog and graph, so even an
// unoffered task or a nonincident edge is visible to every remaining case.
func TestIncrementalCaseKeys(t *testing.T) {
	base := map[string]any{
		"version": 4, "instruction": "classify", "task_catalog": []any{
			map[string]any{"id": "T1", "title": "first", "description": "original"},
			map[string]any{"id": "T2", "title": "second"},
		}, "task_relationships": []any{}, "cases": []any{
			map[string]any{"case_id": "A1", "task_options": []string{"T1"}, "activity": map[string]any{"direct_user_segments": []string{"first"}, "preceding_user_context": []string{"context"}}},
			map[string]any{"case_id": "A2", "task_options": []string{"T2"}, "activity": map[string]any{"direct_user_segments": []string{"second"}}},
		},
	}
	key := func(v map[string]any) map[string]string {
		t.Helper()
		b, _ := json.Marshal(v)
		keys, err := incrementalCaseKeys(append([]byte(attributionprovider.BatchPreamble), b...))
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	original := key(base)
	mutate := func(fn func(map[string]any)) map[string]string {
		t.Helper()
		b, _ := json.Marshal(base)
		var v map[string]any
		_ = json.Unmarshal(b, &v)
		fn(v)
		return key(v)
	}
	cases := func(v map[string]any) []any { return v["cases"].([]any) }
	catalog := func(v map[string]any) []any { return v["task_catalog"].([]any) }
	for _, tc := range []struct {
		name    string
		change  func(map[string]any)
		changed []string
	}{
		{"append", func(v map[string]any) {
			v["cases"] = append(cases(v), map[string]any{"case_id": "A3", "task_options": []string{"T1"}, "activity": map[string]any{"direct_user_segments": []string{"new"}}})
		}, []string{"A3"}},
		{"new unoffered task", func(v map[string]any) {
			v["task_catalog"] = append(catalog(v), map[string]any{"id": "T3", "title": "third"})
		}, []string{"A1", "A2"}},
		{"unoffered catalog description", func(v map[string]any) {
			v["task_catalog"] = append(catalog(v), map[string]any{"id": "T3", "title": "third", "description": "changed"})
		}, []string{"A1", "A2"}},
		{"edge only, unrelated to offers", func(v map[string]any) {
			v["task_catalog"] = append(catalog(v), map[string]any{"id": "T3"}, map[string]any{"id": "T4"})
			v["task_relationships"] = []any{map[string]any{"from_id": "T3", "to_id": "T4", "kind": "related"}}
		}, []string{"A1", "A2"}},
		{"retrospective offered task", func(v map[string]any) {
			v["task_catalog"] = append(catalog(v), map[string]any{"id": "T3", "title": "third"})
			cases(v)[0].(map[string]any)["task_options"] = []string{"T1", "T3"}
		}, []string{"A1", "A2"}},
		{"description", func(v map[string]any) { catalog(v)[0].(map[string]any)["description"] = "edited" }, []string{"A1", "A2"}},
		{"graph", func(v map[string]any) {
			v["task_relationships"] = []any{map[string]any{"from_id": "T1", "to_id": "T2", "kind": "related"}}
		}, []string{"A1", "A2"}},
		{"related neighbor metadata", func(v map[string]any) {
			v["task_relationships"] = []any{map[string]any{"from_id": "T1", "to_id": "T2", "kind": "related"}}
			catalog(v)[1].(map[string]any)["description"] = "changed neighbor"
		}, []string{"A1", "A2"}},
		{"unrelated neighbor metadata", func(v map[string]any) {
			catalog(v)[1].(map[string]any)["description"] = "changed neighbor"
		}, []string{"A1", "A2"}},
		{"replaced source", func(v map[string]any) {
			cases(v)[0].(map[string]any)["activity"].(map[string]any)["direct_user_segments"] = []string{"replacement"}
		}, []string{"A1"}},
		{"deleted source", func(v map[string]any) { v["cases"] = cases(v)[1:] }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := mutate(tc.change)
			changed := map[string]bool{}
			for id, value := range now {
				if original[id] != value {
					changed[id] = true
				}
			}
			if len(changed) != len(tc.changed) {
				t.Fatalf("changed=%v expected=%v", changed, tc.changed)
			}
			for _, id := range tc.changed {
				if !changed[id] {
					t.Fatalf("%s not invalidated", id)
				}
			}
		})
	}
	// With the edge already present, editing the unoffered endpoint invalidates
	// both cases because the full catalog remains on the provider wire.
	linked := mutate(func(v map[string]any) {
		v["task_relationships"] = []any{map[string]any{"from_id": "T1", "to_id": "T2", "kind": "related"}}
	})
	edited := mutate(func(v map[string]any) {
		v["task_relationships"] = []any{map[string]any{"from_id": "T1", "to_id": "T2", "kind": "related"}}
		catalog(v)[1].(map[string]any)["description"] = "changed neighbor"
	})
	if linked["A1"] == edited["A1"] {
		t.Fatal("related unoffered endpoint metadata did not invalidate A1")
	}
}
