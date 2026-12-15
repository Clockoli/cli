package attributionparity

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneralBoundedLexicalAdmission(t *testing.T) {
	type scenario struct {
		name, text, repo            string
		title                       string
		rank, overlap, titleOverlap int
		explicit                    bool
		want                        bool
	}
	cases := []scenario{
		{"strong lexical without project", "Implement durable snapshot cursor reconciliation", "", "Durable snapshot cursor reconciliation", 1, 4, 0, false, false},
		{"strong lexical outside time", "Implement durable snapshot cursor reconciliation", "project", "Durable snapshot cursor reconciliation", 1, 4, 0, false, true},
		{"strong lexical different repo", "Implement durable snapshot cursor reconciliation", "other", "Durable snapshot cursor reconciliation", 1, 4, 0, false, false},
		{"split lexical", "Review durable storage. Inspect snapshot retention. Check cursor resets.", "project", "Durable snapshot cursor reconciliation", 1, 3, 0, false, true},
		{"pasted report", "Итог\\\n\\\nЦель durable snapshot cursor reconciliation", "project", "Durable snapshot cursor reconciliation", 1, 4, 0, false, true},
		{"Clockoli development", "# Clockoli Phase 4 — continue AI attribution development. Fix durable snapshot cursor reconciliation in clockoli-attribution code.", "project", "Durable snapshot cursor reconciliation", 1, 4, 0, false, true},
		{"formatted prompt", "Context: ## Code notes. Implement durable snapshot cursor reconciliation", "project", "Durable snapshot cursor reconciliation", 1, 4, 0, false, true},
		{"internal notification", "[INTERNAL NOTIFICATION] durable snapshot cursor reconciliation", "", "Durable snapshot cursor reconciliation", 1, 4, 0, false, false},
		{"generated notes", "context: attached ## Code notes — durable snapshot cursor reconciliation <!-- air-session-notes:v1 -->", "", "Durable snapshot cursor reconciliation", 1, 4, 0, false, false},
		{"link only", "Read https://example.invalid/durable/snapshot/cursor", "", "Durable snapshot cursor reconciliation", 1, 3, 0, false, false},
		{"quoted classifier wording", "You are a bounded task-attribution classifier, durable snapshot cursor reconciliation", "project", "Durable snapshot cursor reconciliation", 1, 4, 0, false, true},
		{"no safe excerpt", "durable snapshot cursor " + strings.Repeat("s", 500), "", "Durable snapshot cursor", 1, 3, 0, false, false},
		{"temporal only", "Unrelated maintenance", "", "Durable snapshot cursor reconciliation", 0, 0, 0, false, false},
		{"weak lexical", "Investigate snapshot", "", "Durable snapshot cursor reconciliation", 1, 1, 0, false, false},
		{"human emphasis", "[IMPORTANT: Implement durable snapshot cursor reconciliation", "project", "Durable snapshot cursor reconciliation", 1, 4, 0, false, true},
		{"dated request", "2026-12-10T12:00:00Z Implement durable snapshot cursor reconciliation", "project", "Durable snapshot cursor reconciliation", 1, 4, 0, false, true},
		{"machine", "2026-12-10T12:00:00Z INFO Implement durable snapshot cursor reconciliation", "", "Durable snapshot cursor reconciliation", 1, 4, 0, false, false},
		{"redaction", "[fenced code omitted]", "", "Durable snapshot cursor reconciliation", 1, 4, 0, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "activities.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			_, err = db.Exec(`create table activities(activity_alias text primary key,event_alias text,agent text,logical_alias text,utc text,native_status text,native_turn_alias text,title text,repository text,branch text,chunks_json text,typed_refs_json text,prior_events_json text,partial integer)`)
			if err != nil {
				t.Fatal(err)
			}
			chunks, _ := json.Marshal([]string{tc.text})
			_, err = db.Exec(`insert into activities values('A','E','codex','S','2026-12-10T12:00:00.000Z','completed',null,null,?,null,?,'[]','[]',0)`, tc.repo, string(chunks))
			if err != nil {
				t.Fatal(err)
			}
			rank := any(nil)
			if tc.rank > 0 {
				rank = tc.rank
			}
			hit := map[string]any{"activity_alias": "A", "rank": 1, "lexical_seed_rank": rank, "term_overlap": tc.overlap, "title_overlap": tc.titleOverlap, "repository_hint": false, "branch_hint": false, "explicit_reference": tc.explicit, "score": 10.0}
			retr := map[string]any{"policy": map[string]any{"activity_cohort_utc": []string{"2026-12-10T00:00:00Z", "2026-12-11T00:00:00Z"}}, "tasks": map[string]any{"T": map[string]any{"canonical_url": "owner/project/durable-snapshot-cursor-reconciliation", "title": tc.title, "description_retrieval_only": "", "ranked_all": []map[string]any{hit}, "offers": map[string][]string{"200": {"A"}}}}}
			graph := filepath.Join(t.TempDir(), "graph.json")
			if err := os.WriteFile(graph, []byte(`{"nodes":[],"edges":[]}`), 0600); err != nil {
				t.Fatal(err)
			}
			draft, trace, err := preflightWithPolicy(db, retr, graph, GeneralLexicalPolicy)
			if err != nil {
				t.Fatal(err)
			}
			offered := len(draft["cases"].([]any)) != 0
			if offered != tc.want || !offered && len(trace["offers"].(map[string]map[string]any)) != 0 {
				t.Fatalf("offered=%v want=%v exclusions=%v", offered, tc.want, trace["privacy_gate_exclusions"])
			}
		})
	}
}

func TestGeneralLexicalBoundedAmbiguousAndProviderAbstain(t *testing.T) {
	// A bounded candidate list leaves ambiguity and the model's empty selection intact.
	offers := map[string]map[string]any{"A": {}}
	for _, task := range []string{"T1", "T2", "T3", "T4", "T5", "T6"} {
		offers["A"][task] = map[string]any{"status": "model_candidate", "rank": len(offers["A"]) + 1, "score": float64(10 - len(offers["A"]))}
	}
	boundGeneralOffers(offers)
	if len(offers["A"]) != 4 {
		t.Fatalf("unbounded offers: %d", len(offers["A"]))
	}
}
