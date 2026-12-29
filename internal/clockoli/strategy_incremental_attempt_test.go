package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	d "github.com/Clockoli/cli/internal/strategyd"
	"github.com/Clockoli/cli/pkg/ai"
)

type inertStrategyRunner struct {
	calls        int
	fail         error
	response     []byte
	prompts      [][]byte
	beforeReturn func()
}

func (r *inertStrategyRunner) RunStructured(_ context.Context, request ap.BatchRequest, _ []byte) (ap.StructuredResult, error) {
	r.calls++
	r.prompts = append(r.prompts, append([]byte(nil), request.Prompt...))
	if r.fail != nil {
		return ap.StructuredResult{}, r.fail
	}
	if r.beforeReturn != nil {
		r.beforeReturn()
	}
	response := []byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[]}]}`)
	if r.response != nil {
		response = r.response
	}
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
	recovered, found, err := strategyRecoverCase(root, evidence, contextID, "synthetic-model", nil)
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
	if _, found, err := strategyRecoverCase(other, evidence, contextID, "synthetic-model", nil); !found || err == nil {
		t.Fatalf("uncertain call was retried or forgotten: %t %v", found, err)
	}
	invalid, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bad := &inertStrategyRunner{response: []byte(`{"sessions":[{"id":"unknown","primary":"T1","exceptions":[]}]}`)}
	if _, err := strategyRunPacket(context.Background(), bad, "synthetic-model", invalid, plan.Packets[0], plan.Events, selection); err == nil || bad.calls != 1 {
		t.Fatalf("invalid response was accepted: %d %v", bad.calls, err)
	}
	base := filepath.Join(invalid, "strategy-d-attempts", strategyAttemptDirectoryKey("synthetic-model", sumD(plan.Packets[0].IncrementalRequest())))
	for _, name := range []string{"failed-response", "failed-events.jsonl", "failed-usage.json", "failure.json"} {
		if info, err := os.Stat(filepath.Join(base, name)); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("missing invalid-response provenance %s: %v", name, err)
		}
	}
}

func TestStrategyCommittedPrefixReplaysReceiptAfterInterruptedPublication(t *testing.T) {
	f := newManualStrategyFixture(t)
	path := filepath.Join(f.root, "native.jsonl")
	id, err := f.store.SourceID("claude", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	cursor, ok, err := f.store.Cursor(f.ctx, id)
	if err != nil || !ok {
		t.Fatalf("source cursor: %v %t", err, ok)
	}
	newInput := func() map[string]committedMatchingInput {
		prefix := ai.NewCommittedJSONL(path, ai.ClockoliJSONLCursor{Offset: cursor.Offset, SourceSize: cursor.SourceSize, PrefixSHA256: cursor.Fingerprint, SourceID: cursor.SourceIdentity})
		return map[string]committedMatchingInput{id: {id: id, path: path, agent: "claude", cursor: cursor, prefix: prefix}}
	}
	appendSuffix := func(s string) {
		t.Helper()
		out, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := out.WriteString(s); err != nil {
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
	}
	appendSuffix(`{"type":`)
	runner := &inertStrategyRunner{beforeReturn: func() { appendSuffix(`"assistant"`) }}
	interrupted := errors.New("interrupted after response receipt")
	firstInputs := newInput()
	checks := 0
	first, err := strategyExecuteIncremental(f.ctx, f.store, f.scope, "inert", f.root, runner, f.events, f.records, f.taskIDs, f.at.Add(-time.Hour), f.asOf, 2, 72*time.Hour, func() error {
		checks++
		if checks == 2 {
			// The response is saved. Continue the append just before publication.
			appendSuffix("}\n")
		}
		if err := verifyCommittedInputs(f.ctx, f.store, firstInputs); err != nil {
			return err
		}
		if checks == 2 {
			return interrupted
		}
		return nil
	})
	if !errors.Is(err, interrupted) || first.Calls != 1 || first.Published != 0 {
		t.Fatalf("expected one validated, unpublished response: %+v %v", first, err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.OpenExistingWritable(f.ctx, attributionOptions(filepath.Join(f.root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	restarted := &inertStrategyRunner{}
	for cycle := range 3 {
		appendSuffix("{}\n")
		inputs := newInput()
		got, err := strategyExecuteIncremental(f.ctx, store, f.scope, "inert", f.root, restarted, f.events, f.records, f.taskIDs, f.at.Add(-time.Hour), f.asOf, 2, 72*time.Hour, func() error {
			return verifyCommittedInputs(f.ctx, store, inputs)
		})
		want := 0
		if cycle == 0 {
			want = len(f.events)
		}
		if err != nil || got.Calls != 0 || got.Published != want || restarted.calls != 0 {
			t.Fatalf("cycle %d: %+v %v", cycle, got, err)
		}
	}
}

func TestStrategyPartialPacketRetriesOnlyInvalidCaseOnce(t *testing.T) {
	f := newManualStrategyFixture(t)
	runner := &inertStrategyRunner{response: []byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[{"first":"Q2","last":"Q2","owner":["T1","unrelated"]}]}]}`)}
	run := func(at time.Time) strategyIncrementalSummary {
		t.Helper()
		got, err := strategyExecuteIncremental(f.ctx, f.store, f.scope, "inert", f.root, runner, f.events, f.records,
			f.taskIDs, f.at.Add(-time.Hour), at, 2, 72*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := run(f.asOf)
	if first.Calls != 1 || first.Published != 2 || first.Invalid != 1 {
		t.Fatalf("initial partial publication: %+v", first)
	}
	for i, want := range []string{"assigned", d.TechnicalFailure} {
		v, found, err := f.store.ReadReconciliationCaseSnapshot(f.ctx, f.scope, f.events[i].Evidence, "strategy-d", "inert", "session-d")
		if err != nil || !found || v.State != want || v.Version != 1 {
			t.Fatalf("case %d: %+v %t %v", i, v, found, err)
		}
	}
	if got := run(f.asOf.Add(time.Minute)); got.Calls != 0 || got.Reused != 1 || got.Deferred != 1 {
		t.Fatalf("early replay: %+v", got)
	}
	runner.response = []byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[{"first":"Q1","last":"Q1","owner":["T99"]}]}]}`)
	late := time.Now().UTC().Add(73 * time.Hour)
	if got := run(late); got.Calls != 1 || got.Cases != 1 || got.Invalid != 1 || got.Published != 1 {
		t.Fatalf("one isolated retry: %+v", got)
	}
	var packet d.Packet
	if err := json.Unmarshal([]byte(strings.TrimPrefix(string(runner.prompts[1]), d.IncrementalPrefix())), &packet); err != nil {
		t.Fatal(err)
	}
	if len(packet.Sessions) != 1 || len(packet.Sessions[0].Evaluate) != 1 || packet.Sessions[0].Evaluate[0].Text != f.events[1].Text ||
		len(packet.Sessions[0].Context) != 1 {
		t.Fatal("retry omitted context or re-evaluated a verified instruction")
	}
	for range 3 {
		late = late.Add(time.Hour)
		if got := run(late); got.Calls != 0 || got.Published != 0 || got.Reused != 1 || got.Deferred != 1 {
			t.Fatalf("retry was repeated or re-applied: %+v", got)
		}
	}
}

func TestStrategyInvalidReviewPreservesEarlierValidAssignments(t *testing.T) {
	f := newManualStrategyFixture(t)
	runner := &inertStrategyRunner{}
	got, err := f.run("inert", runner)
	if err != nil || got.Published != 2 {
		t.Fatalf("initial assignments: %+v %v", got, err)
	}
	f.records[0].Description = "Updated genuine catalog context"
	f.asOf = f.asOf.Add(73 * time.Hour)
	runner.response = []byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[{"first":"Q1","last":"Q1","owner":["T99"]}]}]}`)
	got, err = f.run("inert", runner)
	if err != nil || got.Invalid != 1 || got.Published != 1 {
		t.Fatalf("partial reconsideration: %+v %v", got, err)
	}
	v, found, err := f.store.ReadReconciliationCaseSnapshot(f.ctx, f.scope, f.events[0].Evidence, "strategy-d", "inert", "session-d")
	if err != nil || !found || v.State != "assigned" || v.Version != 1 {
		t.Fatalf("technical failure replaced verified assignment: %+v %t %v", v, found, err)
	}
	got, err = f.run("inert", runner)
	if err != nil || got.Calls != 0 || got.Published != 0 {
		t.Fatalf("same failed review was repeated: %+v %v", got, err)
	}
}
