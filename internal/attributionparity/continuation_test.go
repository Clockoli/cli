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
