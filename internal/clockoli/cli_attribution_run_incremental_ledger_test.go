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

// A retained sealed cache is not a durable invocation after a database rollback.
func TestIncrementalRetainedIndexRequiresOriginalLedger(t *testing.T) {
	for _, damage := range []string{"missing usage", "mismatched choice"} {
		t.Run(damage, func(t *testing.T) {
			export := timeExport(t)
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
			stateDB, err := sql.Open("sqlite", state)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := stateDB.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer)`); err != nil {
				t.Fatal(err)
			}
			if err := stateDB.Close(); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{"cache", "store"} {
				if err := os.Mkdir(filepath.Join(root, d), 0700); err != nil {
					t.Fatal(err)
				}
			}
			storeDB := filepath.Join(root, "store", "activity.sqlite")
			args := []string{"attribution", "run", "--db", storeDB, "--directory", export, "--source-map", put("map.json", string(selected)), "--identity-key", put("identity.key", "synthetic-identity"), "--alias-key", put("alias.key", "synthetic-alias"), "--hermes-state", state, "--graph", put("graph.json", `{"nodes":[],"edges":[]}`), "--cache-root", filepath.Join(root, "cache"), "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--cohort-start-utc", "2026-08-25T00:00:00.000Z", "--cutoff-utc", "2026-12-02T00:00:00.000Z", "--complete", "--attest-unfiltered"}
			var out, diag bytes.Buffer
			run := func(argv []string, want int) {
				t.Helper()
				out.Reset()
				diag.Reset()
				if code := Run(argv, &out, &diag); code != want {
					t.Fatalf("code=%d want=%d out=%s diag=%s", code, want, out.String(), diag.String())
				}
			}
			review := append(append([]string{}, args...), "--provider", "codex", "--codex-executable", filepath.Join(t.TempDir(), "never-execute"), "--codex-model", "synthetic-model", "--ack-codex-read-only-risk")
			run(review, 1)
			fixtureCases := func() []struct {
				ID      string   `json:"case_id"`
				Options []string `json:"task_options"`
			} {
				t.Helper()
				paths, err := filepath.Glob(filepath.Join(root, "cache", "*", "port", "batch", "provider-input-draft-v4.json"))
				if err != nil {
					t.Fatal(err)
				}
				var best []struct {
					ID      string   `json:"case_id"`
					Options []string `json:"task_options"`
				}
				for _, path := range paths {
					b, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					var v struct {
						Cases []struct {
							ID      string   `json:"case_id"`
							Options []string `json:"task_options"`
						} `json:"cases"`
					}
					if err := json.Unmarshal(b, &v); err != nil {
						t.Fatal(err)
					}
					if len(v.Cases) > len(best) {
						best = v.Cases
					}
				}
				return best
			}
			response := func() string {
				t.Helper()
				results := []map[string]any{}
				for _, c := range fixtureCases() {
					results = append(results, map[string]any{"case_id": c.ID, "selected_task_ids": c.Options[:1], "confidence": "high", "reason_code": "direct_instruction"})
				}
				b, _ := json.Marshal(map[string]any{"results": results})
				return string(b)
			}
			if len(fixtureCases()) != 1 {
				t.Fatal("expected one original case")
			}
			fixture := put("response.json", response())
			testArgs := append(append([]string{}, args...), "--provider", "test", "--test-response", fixture)
			run(testArgs, 0)
			indexes, err := filepath.Glob(filepath.Join(root, "cache", ".incremental-index-v1", "*.json"))
			if err != nil || len(indexes) != 1 {
				t.Fatalf("original sealed index count=%d err=%v", len(indexes), err)
			}
			originalIndex, err := os.ReadFile(indexes[0])
			if err != nil {
				t.Fatal(err)
			}
			store, err := sql.Open("sqlite", storeDB)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if damage == "missing usage" {
				// Simulate the ledger portion of a rolled-back DB while leaving the
				// independently sealed private cache intact.
				if _, err := store.Exec(`delete from attribution_predictions; delete from attribution_usage`); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := store.Exec(`update attribution_predictions set choice_id=? where invocation_id in (select id from attribution_usage where model_id='synthetic-test')`, strings.Repeat("a", 64)); err != nil {
					t.Fatal(err)
				}
			}
			f, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(`{"type":"response_item","timestamp":"2026-11-20T00:00:04Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Review private task title in foo"}]}}` + "\n"); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			run(review, 1)
			if len(fixtureCases()) != 2 {
				t.Fatal("expected appended case")
			}
			if err := os.WriteFile(fixture, []byte(response()), 0600); err != nil {
				t.Fatal(err)
			}
			run(testArgs, 0)
			if !strings.Contains(out.String(), `"provider_cases":2`) {
				t.Fatalf("stale choice reused despite missing original ledger: %s", out.String())
			}
			var newOffers int
			if err := store.QueryRow(`select count(*) from attribution_predictions where invocation_id=(select id from attribution_usage where model_id='synthetic-test' order by rowid desc limit 1)`).Scan(&newOffers); err != nil || newOffers != 2 {
				t.Fatalf("new invocation offers=%d err=%v", newOffers, err)
			}
			retained, err := os.ReadFile(indexes[0])
			if err != nil || !bytes.Equal(retained, originalIndex) {
				t.Fatal("original sealed index changed")
			}
		})
	}
}
