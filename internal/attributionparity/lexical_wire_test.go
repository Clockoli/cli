package attributionparity

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneralLexicalWireExcludesUnrelatedChunksAndReferences(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "activities.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`create table activities(activity_alias text primary key,event_alias text,agent text,logical_alias text,utc text,native_status text,native_turn_alias text,title text,repository text,branch text,chunks_json text,typed_refs_json text,prior_events_json text,partial integer)`); err != nil {
		t.Fatal(err)
	}
	chunks, _ := json.Marshal([]string{"Authorization: Bearer FAKE_SENTINEL_UNRELATED", "Implement durable snapshot cursor reconciliation", "Run all remaining tests. Install the release.", "Unrelated personal note FAKE_SENTINEL_LAST"})
	refs, _ := json.Marshal([]string{"https://unrelated.example/FAKE_SENTINEL_REF"})
	if _, err := db.Exec(`insert into activities values('A','E','codex','S','2026-12-10T12:00:00.000Z','completed',null,null,'project','FAKE_SENTINEL_BRANCH',?,?,'[]',0)`, string(chunks), string(refs)); err != nil {
		t.Fatal(err)
	}
	hit := map[string]any{"activity_alias": "A", "rank": 1, "lexical_seed_rank": 1, "term_overlap": 4, "title_overlap": 0, "repository_hint": false, "branch_hint": false, "explicit_reference": false, "score": 10.0}
	retr := map[string]any{"policy": map[string]any{"activity_cohort_utc": []string{"2026-12-10T00:00:00Z", "2026-12-11T00:00:00Z"}}, "tasks": map[string]any{"T": map[string]any{"canonical_url": "https://example.invalid/org/project/issues/8?private=FAKE_SENTINEL_QUERY", "title": "Durable snapshot cursor reconciliation password=FAKE_SENTINEL_TITLE", "description_retrieval_only": "Unrelated FAKE_SENTINEL_DESCRIPTION", "ranked_all": []map[string]any{hit}, "offers": map[string][]string{"200": {"A"}}}}}
	graph := filepath.Join(t.TempDir(), "graph.json")
	if err := os.WriteFile(graph, []byte(`{"nodes":[],"edges":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	draft, _, err := preflightWithPolicy(db, retr, graph, GeneralLexicalPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if len(draft["cases"].([]any)) != 1 {
		t.Fatal("work instruction missing")
	}
	caseActivity := draft["cases"].([]any)[0].(map[string]any)["activity"]
	wire, err := json.Marshal(caseActivity)
	if err != nil {
		t.Fatal(err)
	}
	if len(draft["cases"].([]any)) != 1 || !strings.Contains(string(wire), "Implement durable snapshot cursor reconciliation") || !strings.Contains(string(wire), "Install the release.") || strings.Contains(string(wire), "FAKE_SENTINEL") {
		t.Fatal("wire omitted relevant evidence or included unrelated sensitive metadata")
	}
	// Keeping the activity fixed while changing the surviving title must
	// leave the direct evidence byte-identical.
	candidate := retr["tasks"].(map[string]any)["T"].(map[string]any)
	candidate["title"] = "Cursor snapshot reconciliation"
	second, _, err := preflightWithPolicy(db, retr, graph, GeneralLexicalPolicy)
	if err != nil || len(second["cases"].([]any)) != 1 || string(mustJSON(t, second["cases"].([]any)[0].(map[string]any)["activity"])) != string(wire) {
		t.Fatal("candidate-dependent distortion", err)
	}
	if _, err = db.Exec("update activities set repository='unrelated'"); err != nil {
		t.Fatal(err)
	}
	third, trace, err := preflightWithPolicy(db, retr, graph, GeneralLexicalPolicy)
	if err != nil || len(third["cases"].([]any)) != 0 || len(trace["offers"].(map[string]map[string]any)) != 0 {
		t.Fatal("sent unrelated project", err)
	}
	// The owner-private draft retains exact canonical task identity; the
	// separate port serialization projects it out of the provider wire.
	if !strings.Contains(string(mustJSON(t, draft["task_catalog"])), "FAKE_SENTINEL_QUERY") {
		t.Fatal("private canonical task identity was lost")
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
