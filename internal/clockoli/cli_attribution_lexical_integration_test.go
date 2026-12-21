package clockoli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutomaticRunSyntheticLexicalProviderAbstainAndPolicyProvenance(t *testing.T) {
	export := timeExport(t)
	month := filepath.Join(export, "times", "2026-08", "tester.jsonl")
	body, err := os.ReadFile(month)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err = json.Unmarshal(bytes.TrimSpace(body), &record); err != nil {
		t.Fatal(err)
	}
	record["work_item"].(map[string]any)["title"] = "Durable snapshot cursor reconciliation"
	body, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(month, append(body, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "private")
	if err = os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, body string) string {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	source := put("source.jsonl", `{"type":"session_meta","timestamp":"2026-11-20T00:00:00Z","payload":{"id":"synthetic","source":"cli","git":{"repository_url":"https://github.com/acme/foo.git"}}}`+"\n"+`{"type":"response_item","timestamp":"2026-11-20T00:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Implement durable snapshot cursor reconciliation"}]}}`+"\n")
	inventory, _ := json.Marshal(map[string]any{"C1": map[string]any{"agent": "codex", "source_path": source}})
	cache := filepath.Join(root, "cache")
	storeDir := filepath.Join(root, "store")
	if err := os.Mkdir(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--db", filepath.Join(storeDir, "activity.sqlite"), "--directory", export, "--source-map", put("map.json", string(inventory)), "--identity-key", put("identity.key", "synthetic-identity-key"), "--alias-key", put("alias.key", "synthetic-alias-key"), "--graph", put("graph.json", `{"nodes":[],"edges":[]}`), "--cache-root", cache, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--cohort-start-utc", "2026-08-25T00:00:00.000Z", "--cutoff-utc", "2026-12-02T00:00:00.000Z", "--complete", "--attest-unfiltered"}
	review := append(append([]string{}, args...), "--matching-policy", generalLexicalAlgorithmVersion, "--provider", "codex", "--codex-executable", filepath.Join(t.TempDir(), "never-execute"), "--codex-model", "synthetic-model", "--ack-codex-read-only-risk")
	var out, diag bytes.Buffer
	if code := runAttributionRun(review, &out, &diag); code != 1 || !strings.Contains(out.String(), `"state":"review_required"`) {
		t.Fatalf("preparation code=%d state=%q diagnostic=%q", code, out.String(), diag.String())
	}
	files, err := filepath.Glob(filepath.Join(cache, "*", "port", "batch", "provider-input-draft-v4.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("drafts=%d err=%v", len(files), err)
	}
	var draft struct {
		Cases []struct {
			ID      string   `json:"case_id"`
			Options []string `json:"task_options"`
		} `json:"cases"`
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || json.Unmarshal(raw, &draft) != nil || len(draft.Cases) != 1 || len(draft.Cases[0].Options) != 1 {
		t.Fatalf("unexpected synthetic case: cases=%d err=%v", len(draft.Cases), err)
	}
	response, _ := json.Marshal(map[string]any{"results": []any{map[string]any{"case_id": draft.Cases[0].ID, "selected_task_ids": []string{}, "confidence": "abstain", "reason_code": "insufficient"}}})
	run := append(append([]string{}, args...), "--provider", "test", "--test-response", put("response.json", string(response)))
	out.Reset()
	diag.Reset()
	if code := runAttributionRunScopedChecked(run, &out, &diag, true, nil); code != 0 || !strings.Contains(out.String(), `"state":"complete"`) || !strings.Contains(out.String(), `"provider_calls":0`) || !strings.Contains(out.String(), `"published_decisions":1`) {
		t.Fatalf("synthetic run code=%d state=%q diagnostic=%q", code, out.String(), diag.String())
	}
	db, err := sql.Open("sqlite", filepath.Join(storeDir, "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var algorithm string
	if err := db.QueryRow(`select algorithm_version from reconciliation_publications limit 1`).Scan(&algorithm); err != nil || algorithm != generalLexicalAlgorithmVersion {
		t.Fatalf("algorithm=%q err=%v", algorithm, err)
	}
}
