package attributionparity

import "testing"

func TestActionsNeedsAdjacentVerifiedContext(t *testing.T) {
	const run = "https://github.com/acme/build/actions/runs/33"
	const pr = "https://github.com/acme/build/pull/57"
	prev := activity{Logical: "chat", UTC: "2026-01-01T08:00:00Z", Status: "completed", Agent: "codex"}
	follow := activity{Event: "event", Logical: "chat", UTC: "2026-01-01T08:10:00Z", Status: "completed", Agent: "codex", Prior: `["before"]`}
	test := func(r activity, link string, eligible, confirm bool) bool {
		h := ContinuationContext{Actions: map[string]string{"event": link}, ConfirmRun: func(u, v string) string {
			if u != run || v != pr {
				t.Fatal("leaked to unrelated lookup")
			}
			if confirm {
				return "sha"
			}
			return ""
		}}
		offers := map[string]map[string]any{}
		if eligible {
			offers["before"] = map[string]any{"option": map[string]any{"status": "deterministic", "evidence": "direct_implementation"}}
		}
		verifiedActionOffers(map[string]activity{"before": prev, "after": r}, offers, map[string]any{"option": map[string]any{"canonical_url": pr}}, h)
		return len(offers["after"]) > 0
	}
	if !test(follow, run, true, true) || test(follow, run, false, true) || test(follow, run, true, false) || test(follow, "https://github.com/acme/other/actions/runs/33", true, true) {
		t.Fatal("context acceptance mismatch")
	}
	for _, mutate := range []func(*activity){func(r *activity) { r.Logical = "another" }, func(r *activity) { r.Status = "incomplete" }, func(r *activity) { r.Prior = `["before","changed"]` }, func(r *activity) { r.UTC = "2026-01-03T08:00:00Z" }} {
		x := follow
		mutate(&x)
		if test(x, run, true, true) {
			t.Fatal("context escaped")
		}
	}
}
