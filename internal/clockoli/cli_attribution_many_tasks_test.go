package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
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

func TestRankedTokenTasksScopesBeforeSharedTermLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := activitystore.Open(context.Background(), activitystore.Options{DBPath: filepath.Join(dir, "activity.sqlite"), ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	ids := make([]string, 0, 121)
	for i := 0; i < 121; i++ {
		id := s.ScopedID("shared-word-task", fmt.Sprint(i))
		if _, err := s.UpsertAttributionTask(ctx, activitystore.AttributionTask{ID: id, Text: "background cache"}, 0); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	global, truncated, err := s.SearchRankedAttributionTasks(ctx, "cache", 100, nil)
	if err != nil || !truncated {
		t.Fatalf("global fixture: hits=%d truncated=%v err=%v", len(global), truncated, err)
	}
	seen := make(map[string]bool, len(global))
	for _, hit := range global {
		seen[hit.ID] = true
	}
	for _, id := range ids {
		if !seen[id] {
			ranks, atLimit, err := rankedTokenTasks(ctx, s, "cache", map[string]bool{id: true})
			if err != nil || atLimit || ranks[id] != 1 || len(ranks) != 1 {
				t.Fatalf("eligible task lost: ranks=%d atLimit=%v err=%v", len(ranks), atLimit, err)
			}
			return
		}
	}
	t.Fatal("no task beyond global FTS cap")
}

func TestRankedTokenTasksLongBoundedExcerptStillFindsEligible(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := activitystore.Open(context.Background(), activitystore.Options{DBPath: filepath.Join(dir, "activity.sqlite"), ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := s.ScopedID("bounded-long-task", "cache")
	if _, err := s.UpsertAttributionTask(context.Background(), activitystore.AttributionTask{ID: id, Text: "repair cache"}, 0); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for i := 0; i < 150; i++ {
		fmt.Fprintf(&text, "word%d ", i)
	}
	text.WriteString("cache")
	ranks, atLimit, err := rankedTokenTasks(context.Background(), s, text.String(), map[string]bool{id: true})
	if err != nil || atLimit || ranks[id] == 0 {
		t.Fatalf("bounded excerpt lost task: found=%v limit=%v err=%v", ranks[id] != 0, atLimit, err)
	}
}
