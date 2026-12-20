package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ap "github.com/Clockoli/cli/internal/attributionprovider"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type inertStrategyRunner struct {
	calls int
	fail  error
}

func (r *inertStrategyRunner) RunStructured(context.Context, ap.BatchRequest, []byte) (ap.StructuredResult, error) {
	r.calls++
	if r.fail != nil {
		return ap.StructuredResult{}, r.fail
	}
	response := []byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[]}]}`)
	// Build the stream from the exact response; whitespace is significant.
	quoted, _ := json.Marshal(string(response))
	events := []byte(`{"type":"thread.started"}` + "\n" + `{"type":"turn.started"}` + "\n" + `{"type":"item.completed","item":{"type":"agent_message","text":` + string(quoted) + `}}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":12,"output_tokens":3}}`)
	parsed, err := ap.StructuredEvents(events)
	if err != nil {
		return ap.StructuredResult{}, err
	}
	return parsed, nil
}

func TestStrategyAttemptRecoveryAvoidsRepeatedInference(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	evidence, contextID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	event := d.Event{Agent: "claude", Root: "session", Session: "session", Evidence: evidence, At: 2000, Text: "Implement synthetic task"}
	plan, err := d.PrepareIncremental([]d.Event{event}, []d.Record{{Key: "task", Title: "Synthetic task", Start: 1000, End: 3000}}, map[string]bool{evidence: true}, 0, 3000, 2)
	if err != nil || len(plan.Packets) != 1 {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	selection := strategyCaseSelection{ContextIDs: map[string]string{evidence: contextID}}
	runner := &inertStrategyRunner{}
	got, err := strategyRunPacket(context.Background(), runner, "synthetic-model", root, plan.Packets[0], plan.Events, selection)
	if err != nil || runner.calls != 1 || got[evidence].Owner != "T1" {
		t.Fatalf("first call: %+v %d %v", got, runner.calls, err)
	}
	recovered, found, err := strategyRecoverCase(root, evidence, contextID, "synthetic-model")
	if err != nil || !found || recovered.Owner != got[evidence].Owner || recovered.Invocation.ID != got[evidence].Invocation.ID || recovered.Invocation.InputTokens != got[evidence].Invocation.InputTokens {
		t.Fatalf("durable receipt recovery: %+v %t %v", recovered, found, err)
	}
	if _, err := strategyRunPacket(context.Background(), runner, "synthetic-model", root, plan.Packets[0], plan.Events, selection); err == nil || runner.calls != 1 {
		t.Fatalf("duplicate provider call: %d %v", runner.calls, err)
	}
	other, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(other, 0700); err != nil {
		t.Fatal(err)
	}
	failing := &inertStrategyRunner{fail: ap.ErrFailed}
	if _, err := strategyRunPacket(context.Background(), failing, "synthetic-model", other, plan.Packets[0], plan.Events, selection); !errors.Is(err, ap.ErrFailed) {
		t.Fatalf("failure: %v", err)
	}
	if _, found, err := strategyRecoverCase(other, evidence, contextID, "synthetic-model"); !found || err == nil {
		t.Fatalf("uncertain call was retried or forgotten: %t %v", found, err)
	}
}
