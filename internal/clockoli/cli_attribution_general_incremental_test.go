package clockoli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestGeneralIncrementalCaseIsolationAndSubsetWire(t *testing.T) {
	full := map[string]any{"version": float64(4), "instruction": "Classify synthetic cases", "task_catalog": []any{map[string]any{"id": "T1", "title": "First task"}, map[string]any{"id": "T2", "title": "Second task"}}, "task_relationships": []any{}, "cases": []any{map[string]any{"case_id": "A1", "activity": map[string]any{"direct_user_segments": []string{"First task"}}, "task_options": []any{"T1"}}, map[string]any{"case_id": "A2", "activity": map[string]any{"direct_user_segments": []string{"Second task"}}, "task_options": []any{"T2"}}}}
	wireFor := func(value map[string]any) []byte {
		t.Helper()
		projected, err := generalProviderProjection(value)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := attributionparity.SerializeBatch([]byte(attributionprovider.BatchPreamble), projected)
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	wire := wireFor(full)
	original, err := incrementalCaseKeys(wire)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var changed map[string]any
	if err := json.Unmarshal(raw, &changed); err != nil {
		t.Fatal(err)
	}
	changed["task_catalog"] = append(changed["task_catalog"].([]any), map[string]any{"id": "T3", "title": "FAKE_SENTINEL_UNOFFERED"})
	changed["task_catalog"].([]any)[1].(map[string]any)["title"] = "Updated second task"
	current, err := incrementalCaseKeys(wireFor(changed))
	if err != nil {
		t.Fatal(err)
	}
	if original["A1"] != current["A1"] || original["A2"] == current["A2"] {
		t.Fatal("unrelated task invalidated stable case or changed option was reused")
	}
	subset, err := incrementalWire(wire, map[string]bool{"A2": true})
	if err != nil {
		t.Fatal(err)
	}
	cases, err := attributionprovider.ValidateBatchWire(subset)
	if err != nil || len(cases) != 1 || cases[0].ID != "A2" {
		t.Fatalf("invalid reduced case: %d %v", len(cases), err)
	}
	if bytes.Contains(subset, []byte("First task")) || strings.Contains(string(subset), "T1") || !bytes.Contains(subset, []byte("Second task")) {
		t.Fatal("reused case catalog leaked into incremental provider request")
	}
}
