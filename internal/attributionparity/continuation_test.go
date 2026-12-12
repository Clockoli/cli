package attributionparity

import "testing"

func TestVerifiedContinuationScope(t *testing.T) {
	prev := activity{UTC: "2026-12-11T10:00:00.000Z", Logical: "s", Agent: "codex", Status: "completed", Chunks: `["Please implement Delta tracker usage metrics for Atlas workers with indexed collection and inference evidence."]`}
	now := activity{UTC: "2026-12-11T10:20:00.000Z", Logical: "s", Agent: "codex", Status: "completed", Chunks: `["Continue the Atlas indexed collection and check inference evidence."]`}
	title := "Delta tracker usage metrics"
	if _, ok := verifiedContinuation(prev, now, title); !ok {
		t.Fatal("explicit subject continuity lost")
	}
	for _, text := range []string{`["Switch to something else."]`, `["<environment_context>"]`, `["Continue with other unrelated work"]`} {
		now.Chunks = text
		if _, ok := verifiedContinuation(prev, now, title); ok {
			t.Fatal("inherited unverified work")
		}
	}
	now.Chunks = `["продолжай"]`
	if _, ok := verifiedContinuation(prev, now, title); !ok {
		t.Fatal("missed terse request")
	}
	now.Logical = "other"
	if _, ok := verifiedContinuation(prev, now, title); ok {
		t.Fatal("crossed conversation")
	}
	now.Logical = "s"
	prev.Status = "aborted"
	if _, ok := verifiedContinuation(prev, now, title); ok {
		t.Fatal("inherited canceled turn")
	}
}

func TestPriorTaskSurvivesCapAndStopsAtSwitch(t *testing.T) {
	task := "feature"
	tasks := map[string]any{task: map[string]any{"title": "Delta tracker usage metrics", "canonical_url": "https://example.org/delta/issues/5"}}
	for _, stop := range []string{"Switch to another project", "Implement signup for a personal store", "Review issue #33", "Continue with a different task"} {
		rows := map[string]activity{}
		offers := map[string]map[string]any{}
		groups := map[string]string{}
		for i, msg := range []string{"Build Delta tracker usage metrics", "Continue", "Fix the remaining problems", "Optimize the implementation", "Run tests and install the result", stop, "Continue"} {
			id := string(rune('a' + i))
			rows[id] = activity{Alias: id, Logical: "root", Agent: "hermes", UTC: "2026-12-11T1" + string(rune('0'+i)) + ":00:00.000Z", Chunks: `["` + msg + `"]`}
			groups[id] = "verified"
			offers[id] = map[string]any{}
			for _, other := range []string{"ref", "p", "q", "r", "s"} {
				offers[id][other] = map[string]any{"status": "model_candidate", "score": 99.0}
			}
			offers[id]["ref"] = map[string]any{"status": "model_candidate", "evidence": "reference_mention"}
		}
		result := map[string]continuationEvidence{}
		run := func() {
			carryVerified(map[string]string{"a": task}, groups, rows, offers, tasks, nil, result)
			boundGeneralOffers(offers)
		}
		run()
		for _, id := range []string{"b", "c", "d", "e"} {
			if len(offers[id]) != 4 || offers[id]["ref"] == nil || offers[id][task] == nil || offers[id][task].(map[string]any)["status"] != "model_candidate" || result[id].task != task {
				t.Fatal(id, offers[id])
			}
		}
		for _, id := range []string{"a", "f", "g"} {
			if offers[id][task] != nil {
				t.Fatal("leaked predecessor", stop, id)
			}
		}
		groups["b"] = "fork"
		delete(offers["b"], task)
		run()
		if offers["b"][task] != nil {
			t.Fatal("crossed fork")
		}
	}
}
func TestHandoffNeedsUniqueSubjectAndNoFileAccess(t *testing.T) {
	r := activity{Logical: "new", UTC: "2026-12-11T18:00:00Z", Chunks: `["# Files pasted by the user:","## \"# Example Continue catalog telemetry handover\": [private_path omitted]"]`}
	p := activity{Logical: "old", UTC: "2026-12-11T17:00:00Z", Chunks: `["Implement Example catalog telemetry"]`}
	p.Repository.String = "example"
	p.Repository.Valid = true
	tasks := map[string]any{"a": map[string]any{"canonical_url": "https://example.org/example/issues/9"}, "b": map[string]any{"canonical_url": "https://example.org/example/issues/8"}}
	rows := map[string]activity{"x": p, "y": p}
	if _, ok := handoff(r, rows, map[string]string{"x": "a"}, tasks); !ok {
		t.Fatal("explicit handover lost", r.Chunks)
	}
	if _, ok := handoff(r, rows, map[string]string{"x": "a", "y": "b"}, tasks); ok {
		t.Fatal("ambiguous handover")
	}
}
