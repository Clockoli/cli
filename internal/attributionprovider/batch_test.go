package attributionprovider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const syntheticBatchJSON = `{"cases":[{"case_id":"case-1","activity":{"direct_user_segments":["Inspect widget"]},"task_options":["task-1","task-2"]},{"case_id":"case-2","activity":{"direct_user_segments":["Review cache"]},"task_options":["task-2"]}],"instruction":"Classify synthetic cases","task_catalog":[{"id":"task-1"},{"id":"task-2"}],"task_relationships":[],"version":4}`

func syntheticBatch() []byte { return []byte(BatchPreamble + syntheticBatchJSON) }

func TestBatchOfflineValidation(t *testing.T) {
	cases, err := ValidateBatchWire(syntheticBatch())
	if err != nil || len(cases) != 2 || cases[0].ID != "case-1" {
		t.Fatalf("wire: %v %+v", err, cases)
	}
	answer := `{"results":[{"case_id":"case-2","selected_task_ids":[],"confidence":"abstain","reason_code":"insufficient"},{"case_id":"case-1","selected_task_ids":["task-1","task-2"],"confidence":"high","reason_code":"direct_instruction"}]}`
	got, err := DecodeBatchResponse([]byte(answer), cases)
	if err != nil || len(got) != 2 || got[0].ID != "case-1" || len(got[0].SelectedTaskIDs) != 2 {
		t.Fatalf("response: %v %+v", err, got)
	}
	for _, bad := range []string{
		`{"results":[{"case_id":"case-1","selected_task_ids":[],"confidence":"high","reason_code":"unrelated"}]}`,
		`{"results":[{"case_id":"case-1","selected_task_ids":[],"confidence":"high","reason_code":"unrelated"},{"case_id":"case-1","selected_task_ids":[],"confidence":"high","reason_code":"unrelated"}]}`,
		`{"results":[{"case_id":"case-1","selected_task_ids":["task-9"],"confidence":"high","reason_code":"review"},{"case_id":"case-2","selected_task_ids":[],"confidence":"high","reason_code":"unrelated"}]}`,
		`{"results":[{"case_id":"case-1","selected_task_ids":["task-1","task-1"],"confidence":"high","reason_code":"review"},{"case_id":"case-2","selected_task_ids":[],"confidence":"high","reason_code":"unrelated"}]}`,
		`{"results":[{"case_id":"case-1","selected_task_ids":[],"confidence":"invalid","reason_code":"unrelated"},{"case_id":"case-2","selected_task_ids":[],"confidence":"high","reason_code":"unrelated"}]}`,
		`{"results":[],"results":[]}`, `{"results":[],"extra":1}`, `{"results":null}`,
	} {
		if _, err := DecodeBatchResponse([]byte(bad), cases); !errors.Is(err, ErrInvalidOutput) {
			t.Fatalf("accepted invalid response: %v", err)
		}
	}
	for _, bad := range []string{
		strings.Replace(syntheticBatchJSON, `"case_id":"case-2"`, `"case_id":"case-1"`, 1),
		strings.Replace(syntheticBatchJSON, `"task_options":["task-2"]`, `"task_options":["task-9"]`, 1),
		strings.Replace(syntheticBatchJSON, `"task_options":["task-1","task-2"]`, `"task_options":["task-1","task-1"]`, 1),
		strings.Replace(syntheticBatchJSON, `"version":4`, `"version":4,"version":4`, 1),
	} {
		if _, err := ValidateBatchWire([]byte(BatchPreamble + bad)); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("accepted invalid wire: %v", err)
		}
	}
	if _, err := ValidateBatchWire([]byte("changed preamble" + syntheticBatchJSON)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("preamble: %v", err)
	}
}

func TestBatchEventsOneInvocationUsage(t *testing.T) {
	cases, _ := ValidateBatchWire(syntheticBatch())
	answer := `{"results":[{"case_id":"case-1","selected_task_ids":[],"confidence":"high","reason_code":"unrelated"},{"case_id":"case-2","selected_task_ids":[],"confidence":"abstain","reason_code":"insufficient"}]}`
	quoted, _ := json.Marshal(answer)
	events := `{"type":"thread.started"}` + "\n" + `{"type":"turn.started"}` + "\n" + `{"type":"item.completed","item":{"type":"agent_message","text":` + string(quoted) + `}}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":321,"cached_input_tokens":120,"output_tokens":42}}`
	got, err := decodeBatchEvents([]byte(events), cases)
	if err != nil || len(got.Results) != 2 || got.InputTokens != 321 || got.CachedInputTokens == nil || *got.CachedInputTokens != 120 || got.OutputTokens != 42 {
		t.Fatalf("events: %v %+v", err, got)
	}
	for _, suffix := range []string{`{"type":"item.completed","item":{"type":"command_execution"}}`, `{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":2}}`, `{"type":"mystery"}`} {
		if _, err := decodeBatchEvents([]byte(events+"\n"+suffix), cases); !errors.Is(err, ErrInvalidOutput) {
			t.Fatalf("accepted event: %v", err)
		}
	}
	if _, err := decodeBatchEvents([]byte(strings.Replace(events, `"input_tokens":321`, `"input_tokens":-1`, 1)), cases); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("negative usage: %v", err)
	}
}

func TestBatchRejectsBeforeExecutable(t *testing.T) {
	p := Provider{Executable: filepath.Join(t.TempDir(), "missing"), Model: "synthetic-model"}
	if _, err := p.RunBatch(context.Background(), BatchRequest{Prompt: syntheticBatch()}); !errors.Is(err, ErrConsentRequired) {
		t.Fatalf("consent: %v", err)
	}
	if _, err := p.RunBatch(context.Background(), BatchRequest{Consent: true, Prompt: []byte("wrong")}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("wire: %v", err)
	}
	if _, err := p.RunBatch(context.Background(), BatchRequest{Consent: true, Prompt: syntheticBatch()}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("executable: %v", err)
	}
}

func TestBatchSyntheticSubprocessOneCallExactStdin(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires the Unix shell fixture")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "fake-codex")
	// Only a local shell fixture executes; it never invokes Codex or a model.
	script := `#!/bin/sh
printf 'x' >> "$HOME/calls"
cat > "$HOME/stdin"
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"{\"results\":[{\"case_id\":\"case-1\",\"selected_task_ids\":[\"task-1\"],\"confidence\":\"high\",\"reason_code\":\"direct_instruction\"},{\"case_id\":\"case-2\",\"selected_task_ids\":[],\"confidence\":\"abstain\",\"reason_code\":\"insufficient\"}]}"}}' '{"type":"turn.completed","usage":{"input_tokens":321,"output_tokens":42}}'
`
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	prompt := syntheticBatch()
	got, err := (Provider{Executable: exe, Model: "synthetic-model"}).RunBatch(context.Background(), BatchRequest{Consent: true, Prompt: prompt})
	if err != nil || len(got.Results) != 2 || got.InputTokens != 321 || got.OutputTokens != 42 || got.Latency <= 0 {
		t.Fatalf("synthetic batch: %v %+v", err, got)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(calls) != "x" {
		t.Fatalf("expected one process: %v", err)
	}
	stdin, err := os.ReadFile(filepath.Join(dir, "stdin"))
	if err != nil || string(stdin) != string(prompt) {
		t.Fatalf("stdin bytes changed: %v", err)
	}
}

func TestRecordedBatchOfflineParity(t *testing.T) {
	dir := os.Getenv("CLOCKOLI_BATCH_PARITY_DIR")
	if dir == "" {
		t.Skip("restricted recorded wire directory not configured")
	}
	wire, err := os.ReadFile(filepath.Join(dir, "provider-wire-stdin.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// This assertion checks the exact supplied preamble and JSON bytes, without storing private input in the repository.
	if fmt.Sprintf("%x", sha256.Sum256(wire)) != "30864943d674b458698eee5044eb14b52327aca94feda596ef2384f3240e27f1" {
		t.Fatal("recorded wire bytes changed")
	}
	var expectedSchema, actualSchema any
	schemaRaw, err := os.ReadFile(filepath.Join(dir, "response-schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(schemaRaw, &expectedSchema) != nil || json.Unmarshal(batchSchema(24), &actualSchema) != nil {
		t.Fatal("schema JSON invalid")
	}
	if fmt.Sprint(expectedSchema) != fmt.Sprint(actualSchema) {
		t.Fatal("batch response schema differs from recorded schema")
	}
	cases, err := ValidateBatchWire(wire)
	if err != nil {
		t.Fatalf("recorded wire rejected: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "model-final-3.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeBatchResponse(raw, cases)
	if err != nil || len(got) != len(cases) {
		t.Fatalf("recorded response rejected: %v", err)
	}
}

func TestRussianPasswordStaleWire(t *testing.T) {
	for _, replacement := range []string{"пароль Fake_Value_42", "\\u043fароль: Fake_Value_42"} {
		raw := strings.Replace(syntheticBatchJSON, "Inspect widget", replacement, 1)
		if _, err := ValidateBatchWire([]byte(BatchPreamble + raw)); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal("accepted a credential from an older sealed batch")
		}
	}
}
