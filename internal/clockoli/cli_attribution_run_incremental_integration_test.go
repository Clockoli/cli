package clockoli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAttributionRunReportUnknownProviderCalls(t *testing.T) {
	var out bytes.Buffer
	if attributionRunReport(&out, "partial", 1, "", -1, 0) != 0 {
		t.Fatal("report failed")
	}
	var report map[string]any
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if value, exists := report["provider_calls"]; !exists || value != nil {
		t.Fatalf("uncertain call count must be explicit null, got %v", value)
	}
}

func TestAttributionRunIncrementalAppendReusesPriorCase(t *testing.T) {
	export := timeExport(t)
	// A second catalog task is never offered to the synthetic journal. Its
	// description nevertheless remains visible in the complete provider wire.
	timeFile := filepath.Join(export, "times", "2026-08", "tester.jsonl")
	originalTime, err := os.ReadFile(timeFile)
	if err != nil {
		t.Fatal(err)
	}
	var other map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(originalTime), &other); err != nil {
		t.Fatal(err)
	}
	otherURL := "https://github.com/acme/other/issues/999"
	other["id"] = "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	other["work_item"] = map[string]any{"kind": "github_issue", "id": "url:" + otherURL, "url": otherURL, "title": "Disconnected waterfall"}
	other["description"] = "Unrelated baseline"
	otherBytes, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(timeFile, append(append(originalTime, otherBytes...), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	indexFile := filepath.Join(export, ".clockoli", "tasks.json")
	indexBytes, err := os.ReadFile(indexFile)
	if err != nil {
		t.Fatal(err)
	}
	var index map[string]any
	if err := json.Unmarshal(indexBytes, &index); err != nil {
		t.Fatal(err)
	}
	index["tasks"].(map[string]any)[otherURL] = map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{other["id"].(string)}}
	indexBytes, err = json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexFile, indexBytes, 0600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, content string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	journal := put("journal.jsonl", `{"type":"session_meta","timestamp":"2026-11-20T00:00:00Z","payload":{"id":"synthetic","source":"cli","git":{"repository_url":"https://github.com/acme/foo.git"}}}`+"\n"+`{"type":"response_item","timestamp":"2026-11-20T00:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title in foo"}]}}`+"\n")
	selected, _ := json.Marshal(map[string]any{"C1": map[string]any{"agent": "codex", "source_path": journal}})
	state := filepath.Join(root, "state.sqlite")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"cache", "store"} {
		if err := os.Mkdir(filepath.Join(root, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Historical files precede the first valid index in directory iteration.
	// A bounded scan must reach that sealed decision without deleting anything.
	indexDir := incrementalIndexDir(filepath.Join(root, "cache"))
	if err := os.Mkdir(indexDir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1025; i++ {
		name := filepath.Join(indexDir, fmt.Sprintf("!historical-%04d.json", i))
		if err := os.WriteFile(name, []byte(`{}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"attribution", "run", "--db", filepath.Join(root, "store", "activity.sqlite"), "--directory", export, "--source-map", put("map.json", string(selected)), "--identity-key", put("identity.key", "synthetic-identity"), "--alias-key", put("alias.key", "synthetic-alias"), "--hermes-state", state, "--graph", put("graph.json", `{"nodes":[],"edges":[]}`), "--cache-root", filepath.Join(root, "cache"), "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--cohort-start-utc", "2026-08-25T00:00:00.000Z", "--cutoff-utc", "2026-12-02T00:00:00.000Z", "--complete", "--attest-unfiltered"}
	var out, diag bytes.Buffer
	review := append(append([]string{}, args...), "--provider", "codex", "--codex-executable", "/bin/false", "--codex-model", "synthetic-model", "--ack-codex-read-only-risk")
	if code := Run(review, &out, &diag); code != 1 || !strings.Contains(out.String(), `"state":"review_required"`) {
		t.Fatalf("initial prep: %d %s %s", code, out.String(), diag.String())
	}
	drafts, _ := filepath.Glob(filepath.Join(root, "cache", "*", "port", "batch", "provider-input-draft-v4.json"))
	if len(drafts) != 1 {
		t.Fatalf("drafts: %v", drafts)
	}
	type item struct {
		ID      string   `json:"case_id"`
		Options []string `json:"task_options"`
	}
	readCases := func(path string) []item {
		t.Helper()
		raw, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		var v struct {
			Cases []item `json:"cases"`
		}
		if json.Unmarshal(raw, &v) != nil {
			t.Fatal("draft")
		}
		return v.Cases
	}
	first := readCases(drafts[0])
	if len(first) != 1 {
		t.Fatalf("initial cases: %v", first)
	}
	initialDraft, err := os.ReadFile(drafts[0])
	if err != nil {
		t.Fatal(err)
	}
	var originalCatalog struct {
		TaskCatalog []map[string]json.RawMessage `json:"task_catalog"`
	}
	if err := json.Unmarshal(initialDraft, &originalCatalog); err != nil {
		t.Fatal(err)
	}
	var catalogCheck struct {
		TaskCatalog []struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"task_catalog"`
	}
	if err := json.Unmarshal(initialDraft, &catalogCheck); err != nil || len(catalogCheck.TaskCatalog) != 2 {
		t.Fatalf("expected two provider-visible catalog tasks: %d %v", len(catalogCheck.TaskCatalog), err)
	}
	var unofferedID string
	for _, task := range catalogCheck.TaskCatalog {
		if task.URL == otherURL {
			unofferedID = task.ID
		}
	}
	if unofferedID == "" {
		t.Fatal("second task missing from provider catalog")
	}
	for _, option := range first[0].Options {
		if option == unofferedID {
			t.Fatal("second task unexpectedly offered")
		}
	}
	response := func(cases []item) string {
		results := []map[string]any{}
		for _, c := range cases {
			if len(c.Options) == 0 {
				t.Fatal("synthetic case has no options")
			}
			results = append(results, map[string]any{"case_id": c.ID, "selected_task_ids": c.Options[:1], "confidence": "high", "reason_code": "direct_instruction"})
		}
		b, _ := json.Marshal(map[string]any{"results": results})
		return string(b)
	}
	fixture := put("response.json", response(first))
	testArgs := append(append([]string{}, args...), "--provider", "test", "--test-response", fixture)
	out.Reset()
	diag.Reset()
	if code := Run(testArgs, &out, &diag); code != 0 {
		t.Fatalf("initial run: %d %s %s", code, out.String(), diag.String())
	}
	f, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"type":"response_item","timestamp":"2026-11-20T00:00:04Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Review private task title in foo"}]}}` + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	if code := Run(review, &out, &diag); code != 1 {
		t.Fatalf("append prep: %d %s %s", code, out.String(), diag.String())
	}
	drafts, _ = filepath.Glob(filepath.Join(root, "cache", "*", "port", "batch", "provider-input-draft-v4.json"))
	if len(drafts) < 2 {
		t.Fatalf("append drafts: %v", drafts)
	}
	var next []item
	for _, path := range drafts {
		v := readCases(path)
		if len(v) > len(next) {
			next = v
		}
	}
	if len(next) != 2 {
		t.Fatalf("append cases: %v", next)
	}
	if err := os.WriteFile(fixture, []byte(response(next)), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	if code := Run(testArgs, &out, &diag); code != 0 || !strings.Contains(out.String(), `"state":"complete"`) {
		t.Fatalf("append run: %d %s %s", code, out.String(), diag.String())
	}
	read, err := sql.Open("sqlite", filepath.Join(root, "store", "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	var usage int
	if err := read.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-test'`).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if usage != 2 {
		t.Fatalf("usage=%d", usage)
	}
	var inputTokens, outputTokens int64
	if err := read.QueryRow(`select sum(input_tokens),sum(output_tokens) from attribution_usage where model_id='synthetic-test'`).Scan(&inputTokens, &outputTokens); err != nil || inputTokens != 0 || outputTokens != 0 {
		t.Fatalf("synthetic usage tokens=%d/%d err=%v", inputTokens, outputTokens, err)
	}
	var offers int
	if err := read.QueryRow(`select count(*) from attribution_predictions where invocation_id=(select id from attribution_usage where model_id='synthetic-test' order by rowid desc limit 1)`).Scan(&offers); err != nil {
		t.Fatal(err)
	}
	if offers != 1 {
		t.Fatalf("new invocation classified %d offers, expected one", offers)
	}
	// The subset response is stored under the incremental batch workspace, not
	// the complete preparation workspace. Replaying it must retain the original
	// confidence and reason rather than reconstructing placeholder metadata.
	indexes, err := filepath.Glob(filepath.Join(root, "cache", ".incremental-index-v1", "*.json"))
	if err != nil || len(indexes) < 2 {
		t.Fatalf("expected both original and appended decision indexes: count=%d err=%v", len(indexes), err)
	}
	before := make(map[string]string, 2)
	for _, path := range indexes {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var index incrementalIndex
		if json.Unmarshal(raw, &index) == nil && len(index.Entries) != 0 {
			before[path] = string(raw)
		}
	}
	if len(before) != 2 {
		t.Fatalf("expected two sealed decision indexes: count=%d", len(before))
	}
	out.Reset()
	diag.Reset()
	if code := Run(testArgs, &out, &diag); code != 0 || !strings.Contains(out.String(), `"provider_calls":0`) {
		t.Fatalf("subset replay: %d %s %s", code, out.String(), diag.String())
	}
	if err := read.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-test'`).Scan(&usage); err != nil || usage != 2 {
		t.Fatalf("subset replay duplicated usage: %d %v", usage, err)
	}
	for path, original := range before {
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != original {
			t.Fatal("subset replay altered sealed original decision metadata")
		}
	}
	// Only the unoffered task's provider-visible graph description changes.
	// The case IDs, evidence, offers and journal prefix are unchanged.
	if err := os.WriteFile(filepath.Join(root, "graph.json"), []byte(`{"nodes":[{"url":"https://github.com/other/repo/issues/9","body_excerpt":"unrelated"},{"url":"https://github.com/acme/other/issues/999","body_excerpt":"Revised unoffered catalog description"}],"edges":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	code := Run(testArgs, &out, &diag)
	newDrafts, err := filepath.Glob(filepath.Join(root, "cache", "*", "port", "batch", "provider-input-draft-v4.json"))
	if err != nil {
		t.Fatal(err)
	}
	changedCatalog := false
	for _, path := range newDrafts {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var draft struct {
			TaskCatalog []map[string]json.RawMessage `json:"task_catalog"`
			Cases       []item                       `json:"cases"`
		}
		if err := json.Unmarshal(data, &draft); err != nil {
			t.Fatal(err)
		}
		if len(draft.Cases) != len(next) || len(draft.TaskCatalog) != len(originalCatalog.TaskCatalog) {
			continue
		}
		for i, candidate := range draft.Cases {
			if candidate.ID != next[i].ID || !reflect.DeepEqual(candidate.Options, next[i].Options) {
				t.Fatal("catalog-only fixture changed case identity or offers")
			}
		}
		for i, task := range draft.TaskCatalog {
			current, _ := json.Marshal(task)
			prior, _ := json.Marshal(originalCatalog.TaskCatalog[i])
			if string(task["id"]) == `"`+unofferedID+`"` && !bytes.Equal(current, prior) {
				changedCatalog = true
			}
		}
	}
	if !changedCatalog {
		t.Fatal("fixture did not change provider-visible unoffered description")
	}
	if err := read.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-test'`).Scan(&usage); err != nil || usage != 3 {
		t.Fatalf("catalog edit usage=%d err=%v; code=%d out=%s diag=%s", usage, err, code, out.String(), diag.String())
	}
	// The test provider consumes a fixture, not an external provider call;
	// the third durable invocation above proves the changed catalog was rerun.
	if code != 0 || !strings.Contains(out.String(), `"provider_cases":2`) || !strings.Contains(out.String(), `"provider_calls":0`) {
		t.Fatalf("unoffered catalog edit synthetic publication failed: %d %s %s", code, out.String(), diag.String())
	}
	remaining, err := os.ReadDir(indexDir)
	if err != nil || len(remaining) < 1027 {
		t.Fatalf("historical indexes or sealed decision discarded: count=%d err=%v", len(remaining), err)
	}
}
