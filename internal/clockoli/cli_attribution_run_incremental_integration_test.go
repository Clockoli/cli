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
	// A second local task is never offered to the synthetic journal. Its
	// description must not enter the provider wire or invalidate a case.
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
	review := append(append([]string{}, args...), "--provider", "codex", "--codex-executable", filepath.Join(t.TempDir(), "never-execute"), "--codex-model", "synthetic-model", "--ack-codex-read-only-risk")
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
	if err := json.Unmarshal(initialDraft, &catalogCheck); err != nil || len(catalogCheck.TaskCatalog) != 1 {
		t.Fatalf("expected only the offered provider catalog task: %d %v", len(catalogCheck.TaskCatalog), err)
	}
	for _, task := range catalogCheck.TaskCatalog {
		if task.URL == otherURL {
			t.Fatal("unrelated task leaked into provider catalog")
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
	read, err := sql.Open("sqlite", filepath.Join(root, "store", "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	publicationState := func() (int64, string) {
		t.Helper()
		var version int64
		var invocation sql.NullString
		if err := read.QueryRow(`select p.version,d.invocation_id from reconciliation_publications p join reconciliation_decisions d on d.scope_id=p.scope_id and d.evidence_id=p.evidence_id and d.candidate_set_id=p.candidate_set_id and d.context_id=p.context_id`).Scan(&version, &invocation); err != nil {
			t.Fatal(err)
		}
		return version, invocation.String
	}
	firstVersion, firstInvocation := publicationState()
	var firstEvidence string
	if err := read.QueryRow(`select evidence_id from reconciliation_decisions where invocation_id=?`, firstInvocation).Scan(&firstEvidence); err != nil {
		t.Fatal(err)
	}
	if firstVersion != 1 || firstInvocation == "" {
		t.Fatal("initial decision must retain invocation provenance")
	}
	if _, err := read.Exec(`CREATE TRIGGER reject_incremental_replay_update BEFORE UPDATE ON reconciliation_publications BEGIN SELECT RAISE(FAIL,'replay rewrote publication'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Exec(`CREATE TRIGGER reject_incremental_replay_delete BEFORE DELETE ON reconciliation_decisions BEGIN SELECT RAISE(FAIL,'replay deleted decision'); END`); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	if code := Run(testArgs, &out, &diag); code != 0 || !strings.Contains(out.String(), `"provider_calls":0`) {
		t.Fatalf("exact replay with write rejection: %d %s %s", code, out.String(), diag.String())
	}
	for _, statement := range []string{`DROP TRIGGER reject_incremental_replay_update`, `DROP TRIGGER reject_incremental_replay_delete`} {
		if _, err := read.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if version, invocation := publicationState(); version != firstVersion || invocation != firstInvocation {
		t.Fatalf("exact replay changed publication version or invocation provenance: version %d -> %d; provenance retained=%v", firstVersion, version, invocation == firstInvocation)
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
	var usage int
	if err := read.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-test'`).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if usage != 2 {
		t.Fatalf("usage=%d", usage)
	}
	var retained sql.NullString
	if err := read.QueryRow(`select d.invocation_id from reconciliation_decisions d join reconciliation_publications p on p.evidence_id=d.evidence_id and p.scope_id=d.scope_id and p.candidate_set_id=d.candidate_set_id and p.context_id=d.context_id where d.evidence_id=?`, firstEvidence).Scan(&retained); err != nil {
		// The old row can be superseded, but its replacement must still point
		// to the paid invocation rather than inventing a free decision.
		t.Fatal(err)
	}
	if retained.String != firstInvocation {
		t.Fatalf("reused decision lost original invocation: got=%q want=%q", retained.String, firstInvocation)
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
	var priorVersion int64
	if err := read.QueryRow(`select version from reconciliation_publications where evidence_id=?`, firstEvidence).Scan(&priorVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Exec(`CREATE TRIGGER reject_subset_replay_update BEFORE UPDATE ON reconciliation_publications BEGIN SELECT RAISE(FAIL,'subset replay rewrote publication'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Exec(`CREATE TRIGGER reject_subset_replay_delete BEFORE DELETE ON reconciliation_decisions BEGIN SELECT RAISE(FAIL,'subset replay deleted decision'); END`); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	if code := Run(testArgs, &out, &diag); code != 0 || !strings.Contains(out.String(), `"provider_calls":0`) {
		t.Fatalf("subset replay: %d %s %s", code, out.String(), diag.String())
	}
	for _, statement := range []string{`DROP TRIGGER reject_subset_replay_update`, `DROP TRIGGER reject_subset_replay_delete`} {
		if _, err := read.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	var replayVersion int64
	if err := read.QueryRow(`select version from reconciliation_publications where evidence_id=?`, firstEvidence).Scan(&replayVersion); err != nil || replayVersion != priorVersion {
		t.Fatalf("unchanged subset advanced publication: before=%d after=%d err=%v", priorVersion, replayVersion, err)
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
	// Changing an unrelated task's graph description must not alter the
	// provider-visible catalog or invalidate a previously classified case.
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
		for _, task := range draft.TaskCatalog {
			if bytes.Contains(task["url"], []byte(otherURL)) {
				t.Fatal("unrelated task appeared after graph-only edit")
			}
		}
	}
	if err := read.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-test'`).Scan(&usage); err != nil || usage != 2 {
		t.Fatalf("unrelated graph edit usage=%d err=%v; code=%d out=%s diag=%s", usage, err, code, out.String(), diag.String())
	}
	if code != 0 || !strings.Contains(out.String(), `"provider_cases":0`) || !strings.Contains(out.String(), `"provider_calls":0`) {
		t.Fatalf("unrelated graph edit reclassified existing cases: %d %s %s", code, out.String(), diag.String())
	}
	remaining, err := os.ReadDir(indexDir)
	if err != nil || len(remaining) < 1026 {
		t.Fatalf("historical indexes or sealed decision discarded: count=%d err=%v", len(remaining), err)
	}
}
