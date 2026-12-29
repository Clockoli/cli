package attributionnative

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIdentityAndBoundaries(t *testing.T) {
	key := []byte("synthetic-key")
	if got := keyed(key, "event", "codex", "src", "line:1"); len(got) != 24 || got != keyed(key, "event", "codex", "src", "line:1") {
		t.Fatalf("keyed identity: %q", got)
	}
	eid := "C" + keyed(key, "event", "codex", "src", "line:3")
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	lines := []string{
		`{"timestamp":"2026-11-01T00:00:00Z","type":"session_meta","payload":{"id":"native"}}`,
		`{"timestamp":"2026-11-01T00:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}`,
		`{"timestamp":"2026-11-01T00:00:02Z","type":"response_item","payload":{"type":"message","role":"user"}}`,
		`{"timestamp":"2026-11-01T00:00:03Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn"}}`,
		`{"timestamp":"2026-11-01T00:00:04Z","type":"response_item","payload":{"type":"message","role":"user"}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mapped, logical, counts, err := codexBoundaries(path, "src", key, key)
	if err != nil {
		t.Fatal(err)
	}
	if logical == "" || counts["native_turn_associated"] != 1 || counts["unbounded_user_message"] != 1 {
		t.Fatalf("counts: %v", counts)
	}
	if mapped[corpusAlias(key, eid)].Status != "completed" {
		t.Fatal("native turn missing")
	}
}

func codexBoundaries(path, sourceID string, idKey, aliasKey []byte) (map[string]boundary, string, map[string]int, error) {
	return codexBoundariesBefore(path, sourceID, idKey, aliasKey, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
}
