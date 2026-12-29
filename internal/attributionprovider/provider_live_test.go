package attributionprovider

import (
	"context"
	"os"
	"testing"
	"time"
)

// Run only with an explicitly chosen local, already authenticated Codex CLI.
// No historical data or credentials are read by this test fixture.
func TestOptInLiveSyntheticCodex(t *testing.T) {
	if os.Getenv("CLOCKOLI_CODEX_LIVE") != "1" {
		t.Skip("requires explicit opt-in")
	}
	binary, model := os.Getenv("CLOCKOLI_CODEX_BIN"), os.Getenv("CLOCKOLI_CODEX_MODEL")
	if binary == "" || model == "" {
		t.Fatal("set executable and model explicitly")
	}
	r := Request{Consent: true, EvidenceID: "synthetic-activity", Activity: "Inspect the synthetic widget color rendering", Candidates: []Candidate{{ID: "widget-color", Label: "Widget color rendering", Description: "Fix widget color rendering"}, {ID: "other-task", Label: "Other task", Description: "Unrelated fictional task"}}, Timeout: 2 * time.Minute}
	got, err := (Provider{Executable: binary, Model: model}).Run(context.Background(), r)
	if err != nil {
		t.Fatalf("synthetic classification failed (%T)", err)
	}
	if got.InputTokens < 1 || got.OutputTokens < 1 || got.Latency <= 0 {
		t.Fatal("no measured usage or latency")
	}
	t.Logf("synthetic decision=%s selected_count=%d input_tokens=%d output_tokens=%d latency_ms=%d", got.Decision, len(got.Selections), got.InputTokens, got.OutputTokens, got.Latency.Milliseconds())
}
