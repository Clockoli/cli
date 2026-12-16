package attributionparity

import (
	"database/sql"
	"testing"
)

func TestGenericAdjacentBoundaries(t *testing.T) {
	for _, tc := range []string{"adjacent", "different-session", "other-project", "interrupted", "switch", "private", "long-gap", "other-provider", "ambiguous", "strong-current", "new-reference"} {
		t.Run(tc, func(t *testing.T) {
			a := activity{Agent: "kimi", Logical: "one", UTC: "2026-05-01T10:00:00.000Z", Repository: sql.NullString{String: "sample/mill", Valid: true}, Chunks: `["Inspect the rendering path for double-width glyphs."]`, Refs: "[]", Prior: "[]"}
			b := a
			b.UTC = "2026-05-01T10:05:00.000Z"
			b.Chunks = `["Check that again."]`
			b.Prior = `["a"]`
			c := b
			c.UTC = "2026-05-01T10:06:00.000Z"
			c.Prior = `["b"]`
			previous := map[string]string{"b": "a", "c": "b"}
			tasks := map[string]any{}
			ranks := map[string]map[string]map[string]any{}
			offers := map[string]map[string]any{"a": {"one": map[string]any{"status": "model_candidate"}}}
			for _, key := range []string{"one", "two"} {
				tasks[key] = map[string]any{"canonical_url": "https://github.com/sample/mill/issues/1"}
				ranks[key] = map[string]map[string]any{"a": {"repository_hint": true, "term_overlap": 3, "score": 12.0}, "b": {"repository_hint": true, "term_overlap": 0, "rank": 12}, "c": {"repository_hint": true, "term_overlap": 0, "rank": 10}}
			}
			switch tc {
			case "different-session":
				b.Logical = "two"
			case "other-project":
				b.Repository.String = "sample/other"
			case "interrupted":
				previous["b"] = "unverified"
			case "switch":
				b.Chunks = `["Switch to a different task and check that again."]`
			case "private":
				b.Chunks = `["Check that again in my personal project."]`
			case "long-gap":
				b.UTC = "2026-05-03T10:05:00.000Z"
			case "other-provider":
				a.Agent = "codex"
				b.Agent = "codex"
			case "ambiguous":
				offers["a"]["two"] = map[string]any{"status": "model_candidate"}
			case "strong-current":
				offers["b"] = map[string]any{"two": map[string]any{"status": "model_candidate"}}
				ranks["two"]["b"]["term_overlap"] = 3
			case "new-reference":
				b.Refs = `["https://github.com/sample/mill/issues/2"]`
			}
			contexts := map[string]continuationEvidence{}
			genericAdjacent(previous, map[string]activity{"a": a, "b": b, "c": c}, offers, tasks, ranks, contexts)
			if (offers["b"]["one"] != nil) != (tc == "adjacent") || offers["c"]["one"] != nil {
				t.Fatal("continuity crossed a boundary")
			}
			if tc == "adjacent" && (contexts["b"].previous == "" || offers["b"]["one"].(map[string]any)["status"] != "model_candidate") {
				t.Fatal("context became a decision")
			}
		})
	}
}
