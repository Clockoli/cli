package clockoli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestPortInferOneInvocationAndUnchangedCache(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS subprocess fixture")
	}
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	prepared := filepath.Join(dir, "prepared")
	batch := filepath.Join(prepared, "batch")
	if err := os.Mkdir(prepared, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(batch, 0700); err != nil {
		t.Fatal(err)
	}
	wire := `{"cases":[{"case_id":"case-1","activity":{"direct_user_segments":["Inspect widget"]},"task_options":["task-1"]}],"instruction":"Classify synthetic case","task_catalog":[{"id":"task-1"}],"task_relationships":[],"version":4}`
	input := []byte(attributionprovider.BatchPreamble + wire)
	if err := os.WriteFile(filepath.Join(batch, "provider-wire-stdin.txt"), input, 0600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "fake-codex")
	script := `#!/bin/sh
printf 'x' >> "$HOME/calls"
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"{\"results\":[{\"case_id\":\"case-1\",\"selected_task_ids\":[\"task-1\"],\"confidence\":\"high\",\"reason_code\":\"direct_instruction\"}]}"}}' '{"type":"turn.completed","usage":{"input_tokens":321,"output_tokens":42}}'
`
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	args := []string{"attribution", "port-infer", "--prepared", prepared, "--codex-executable", exe, "--codex-model", "synthetic-model", "--reviewed-sha256", fmt.Sprintf("%x", sha256.Sum256(input)), "--ack-codex-read-only-risk"}
	bad := append([]string(nil), args...)
	bad[len(bad)-2] = "0000000000000000000000000000000000000000000000000000000000000000"
	var stdout, stderr bytes.Buffer
	if code := Run(bad, &stdout, &stderr); code == 0 {
		t.Fatal("unreviewed payload allowed invocation")
	}
	if _, err := os.Stat(filepath.Join(dir, "calls")); !os.IsNotExist(err) {
		t.Fatal("provider invoked before reviewed digest matched")
	}
	if code := Run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("infer code %d stderr %q", code, stderr.String())
	}
	first, err := os.ReadFile(filepath.Join(batch, "validated-results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Results []struct {
			ID string `json:"case_id"`
		} `json:"results"`
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
		Invocations  int `json:"invocations"`
	}
	if err := json.Unmarshal(first, &result); err != nil || len(result.Results) != 1 || result.Results[0].ID != "case-1" || result.InputTokens != 321 || result.OutputTokens != 42 || result.Invocations != 1 {
		t.Fatalf("invalid persisted batch result: %v %+v", err, result)
	}
	if code := Run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("cache code %d stderr %q", code, stderr.String())
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(calls) != "x" {
		t.Fatalf("expected exactly one invocation: %v", err)
	}
	second, err := os.ReadFile(filepath.Join(batch, "validated-results.json"))
	if err != nil || !bytes.Equal(first, second) {
		t.Fatal("cache changed saved decision")
	}
	resultPath := filepath.Join(batch, "validated-results.json")
	if err := os.Chmod(resultPath, 0644); err != nil {
		t.Fatal(err)
	}
	if code := Run(args, &stdout, &stderr); code == 0 {
		t.Fatal("exposed provider result was accepted as cache")
	}
	if err := os.Chmod(resultPath, 0600); err != nil {
		t.Fatal(err)
	}
	args[len(args)-4] = "different-model"
	if code := Run(args, &stdout, &stderr); code == 0 {
		t.Fatal("different model reused cached result")
	}
	if len(calls) != 1 {
		t.Fatal("wrong invocation count")
	}
}
