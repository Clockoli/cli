package clockoli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReconcileTaskCatalogBeyondOneHundred(t *testing.T) {
	dir := timeExport(t)
	month := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
	first, err := os.ReadFile(month)
	if err != nil {
		t.Fatal(err)
	}
	data := append([]byte{}, first...)
	index := map[string]any{syntheticTimeURL: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{syntheticTimeID}}}
	var finalURL string
	for i := 0; i < 100; i++ {
		var rec map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(first), &rec); err != nil {
			t.Fatal(err)
		}
		id := syntheticTimeID[:22] + fmt.Sprintf("%04d", i)
		url := fmt.Sprintf("https://github.com/acme/foo/issues/%d", 1000+i)
		start := time.Date(2026, 8, 26, 10, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Minute)
		rec["id"] = id
		rec["work_item"].(map[string]any)["id"] = "url:" + url
		rec["work_item"].(map[string]any)["url"] = url
		rec["work_item"].(map[string]any)["title"] = fmt.Sprintf("Fix different work item %d", i)
		rec["activity"].(map[string]any)["started_at"] = start.Format("2006-01-02T15:04:05.000Z")
		rec["activity"].(map[string]any)["ended_at"] = start.Add(time.Minute).Format("2006-01-02T15:04:05.000Z")
		rec["created_at"] = start.Add(time.Minute + time.Second).Format("2006-01-02T15:04:05.000Z")
		rec["updated_at"] = rec["created_at"]
		encoded, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, append(encoded, '\n')...)
		index[url] = map[string]any{"totalSeconds": 60, "sessionCount": 1, "recordIds": []string{id}}
		finalURL = url
	}
	if err := os.WriteFile(month, data, 0600); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": index})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".clockoli", "tasks.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	source := filepath.Join(t.TempDir(), "source.jsonl")
	prompt, _ := json.Marshal("Fix " + finalURL)
	content := `{"type":"session_meta","timestamp":"2026-08-26T11:39:00Z","payload":{"id":"session","source":"cli"}}` + "\n" + `{"type":"response_item","timestamp":"2026-08-26T11:39:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":` + string(prompt) + `}]}}` + "\n"
	if err := os.WriteFile(source, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	if code := Run(args, &out, &diag); code != 0 || !strings.Contains(out.String(), `"decisions":1`) || !strings.Contains(out.String(), `"exact_only":1`) {
		t.Fatalf("catalog cap: %d %s", code, out.String())
	}
}
