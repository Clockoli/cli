package clockoli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReconcileUsesLatestTaskMetadataAcrossHistoricalIntervals(t *testing.T) {
	dir := timeExport(t)
	month := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
	first, err := os.ReadFile(month)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(first), &record); err != nil {
		t.Fatal(err)
	}
	const laterID = "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	record["id"] = laterID
	record["work_item"].(map[string]any)["title"] = "Revised task title"
	record["description"] = "Updated synthetic description"
	record["activity"].(map[string]any)["started_at"] = "2026-08-26T10:00:00.000Z"
	record["activity"].(map[string]any)["ended_at"] = "2026-08-26T10:10:00.000Z"
	record["created_at"] = "2026-08-26T10:10:05.000Z"
	record["updated_at"] = "2026-08-26T10:10:05.000Z"
	later, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(month, append(first, append(later, '\n')...), 0600); err != nil {
		t.Fatal(err)
	}
	index, err := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{syntheticTimeURL: map[string]any{"totalSeconds": 5820, "sessionCount": 2, "recordIds": []string{syntheticTimeID, laterID}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".clockoli", "tasks.json"), index, 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	source := filepath.Join(t.TempDir(), "source.jsonl")
	content := `{"type":"session_meta","timestamp":"2026-08-26T10:05:00Z","payload":{"id":"session","source":"cli"}}` + "\n" + `{"type":"response_item","timestamp":"2026-08-26T10:05:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix Revised task title"}]}}` + "\n"
	if err := os.WriteFile(source, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	if code := Run(args, &out, &diag); code != 0 || !strings.Contains(out.String(), `"decisions":1`) {
		t.Fatalf("latest task context rejected: %d %s", code, out.String())
	}
}
