package clockoli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestGeneralProviderProjectionKeepsLocalIdentityOutOfWire(t *testing.T) {
	draft := map[string]any{
		"version": float64(4), "instruction": "Classify synthetic cases",
		"task_catalog": []any{
			map[string]any{"id": "model", "title": "Durable snapshot cursor reconciliation password=FAKE_SENTINEL_TITLE", "url": "https://example.invalid/task?private=FAKE_SENTINEL_QUERY", "description_excerpt": "FAKE_SENTINEL_DESCRIPTION"},
			map[string]any{"id": "deterministic", "title": "FAKE_SENTINEL_DETERMINISTIC", "url": "owner/project/deterministic"},
			map[string]any{"id": "dropped", "title": "FAKE_SENTINEL_DROPPED", "url": "owner/project/dropped"},
		},
		"cases":              []any{map[string]any{"case_id": "case-1", "activity": map[string]any{"direct_user_segments": []string{"Implement durable snapshot cursor reconciliation"}}, "task_options": []any{"model"}}},
		"task_relationships": []any{map[string]any{"from_id": "model", "to_id": "deterministic", "kind": "related"}},
	}
	projected, err := generalProviderProjection(draft)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := attributionparity.SerializeBatch([]byte(attributionprovider.BatchPreamble), projected)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := attributionprovider.ValidateBatchWire(wire); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "FAKE_SENTINEL_QUERY") || strings.Contains(string(wire), "FAKE_SENTINEL_DESCRIPTION") || strings.Contains(string(wire), "FAKE_SENTINEL_TITLE") || strings.Contains(string(wire), "FAKE_SENTINEL_DETERMINISTIC") || strings.Contains(string(wire), "FAKE_SENTINEL_DROPPED") || strings.Contains(string(wire), "url") || strings.Contains(string(wire), "description_excerpt") {
		t.Fatal("private task metadata leaked into provider wire")
	}
	local, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(local), "FAKE_SENTINEL_QUERY") || !strings.Contains(string(local), "FAKE_SENTINEL_DETERMINISTIC") {
		t.Fatal("local decision draft lost canonical identity or deterministic task")
	}
}
