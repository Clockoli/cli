package clockoli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestRunCodexOneTimeConsentAndDurableBatch(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS fake Codex adapter")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	root := filepath.Join(home, "private")
	port := filepath.Join(root, "port")
	batch := filepath.Join(port, "batch")
	if err := os.MkdirAll(batch, 0700); err != nil {
		t.Fatal(err)
	}
	wire := []byte(attributionprovider.BatchPreamble + `{"version":4,"instruction":"Classify synthetic cases","task_catalog":[{"id":"task-1"}],"task_relationships":[],"cases":[{"case_id":"case-1","activity":{"direct_user_segments":["Inspect widget"]},"task_options":["task-1"]}]}`)
	cases, err := attributionprovider.ValidateBatchWire(wire)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(batch, "provider-wire-stdin.txt"), wire, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(wire)
	fingerprint := hex.EncodeToString(sum[:])
	exe := filepath.Join(root, "fake-codex")
	script := `#!/bin/sh
printf x >> "$HOME/calls"
cat > "$HOME/stdin"
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"{\"results\":[{\"case_id\":\"case-1\",\"selected_task_ids\":[\"task-1\"],\"confidence\":\"high\",\"reason_code\":\"direct_instruction\"}]}"}}' '{"type":"turn.completed","usage":{"input_tokens":23,"output_tokens":7}}'
`
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := attributionRunFlags{provider: "codex", codexExecutable: exe, codexModel: "synthetic-model"}
	if _, _, err := runAttributionValidatedBatch(c, port, fingerprint, cases); err == nil {
		t.Fatal("ran without consent or reviewed diagnostic")
	}
	if _, err := os.Stat(filepath.Join(home, "calls")); !os.IsNotExist(err) {
		t.Fatal("called provider without authorization")
	}
	path, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err := attributionHistoryConsent(path, true); err != nil || !allowed {
		t.Fatalf("consent: %v", err)
	}
	record, calls, err := runAttributionValidatedBatch(c, port, fingerprint, cases)
	if err != nil || calls != 1 || record.Invocations != 1 || record.InputTokens != 23 || record.OutputTokens != 7 {
		t.Fatalf("consented batch calls=%d record=%+v err=%v", calls, record, err)
	}
	if got, err := os.ReadFile(filepath.Join(home, "stdin")); err != nil || !bytes.Equal(got, wire) {
		t.Fatal("exact validated wire did not reach fake provider")
	}
	if got, err := os.ReadFile(filepath.Join(home, "calls")); err != nil || string(got) != "x" {
		t.Fatal("expected one invocation")
	}
	if _, err := os.Stat(filepath.Join(batch, ".validated-results.incomplete")); !os.IsNotExist(err) {
		t.Fatal("successful invocation left incomplete marker")
	}
	// A new batch with malformed wire must not reach the executable, even
	// under consent. An incomplete marker must prevent an uncertain retry.
	badPort := filepath.Join(root, "bad-port")
	badBatch := filepath.Join(badPort, "batch")
	if err := os.MkdirAll(badBatch, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badBatch, "provider-wire-stdin.txt"), []byte("not a batch"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runAttributionValidatedBatch(c, badPort, fingerprint, cases); err == nil || attributionBatchFailure(err) != "Prepared batch wire invalid; no provider invocation" {
		t.Fatalf("malformed wire diagnostics: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(home, "calls")); string(got) != "x" {
		t.Fatal("malformed wire invoked provider")
	}
	if err := os.WriteFile(filepath.Join(badBatch, "provider-wire-stdin.txt"), wire, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badBatch, ".validated-results.incomplete"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runAttributionValidatedBatch(c, badPort, fingerprint, cases); err == nil || attributionBatchFailure(err) != "Prior provider invocation incomplete; inspect private marker before retry" {
		t.Fatalf("incomplete invocation diagnostics: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(home, "calls")); string(got) != "x" {
		t.Fatal("incomplete invocation repeated provider call")
	}
	if err := os.WriteFile(filepath.Join(badBatch, "validated-results.json"), []byte("not a result"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runAttributionValidatedBatch(c, badPort, fingerprint, cases); err == nil || attributionBatchFailure(err) != "Cached provider result invalid; no reinference" {
		t.Fatalf("cached result diagnostics: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runAttributionValidatedBatch(c, port, fingerprint, cases); err == nil || attributionBatchFailure(err) != "Codex inference authorization revoked; no provider invocation" {
		t.Fatalf("revoked consent diagnostics: %v", err)
	}
	diagnostic := c
	diagnostic.acknowledge, diagnostic.reviewedSHA = true, fingerprint
	if _, calls, err := runAttributionValidatedBatch(diagnostic, port, fingerprint, cases); err != nil || calls != 0 {
		t.Fatalf("reviewed diagnostic cache calls=%d err=%v", calls, err)
	}
	if _, _, err := runAttributionValidatedBatch(diagnostic, port, strings.Repeat("a", 64), cases); err == nil {
		t.Fatal("wrong reviewed hash authorized")
	}
	if _, err := attributionHistoryConsent(path, true); err != nil {
		t.Fatal(err)
	}
	if _, calls, err := runAttributionValidatedBatch(c, port, fingerprint, cases); err != nil || calls != 0 {
		t.Fatalf("replay calls=%d err=%v", calls, err)
	}
	if got, _ := os.ReadFile(filepath.Join(home, "calls")); string(got) != "x" {
		t.Fatal("replay re-invoked provider")
	}
}

func TestRunCodexConsentGateAndReviewedDiagnostic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	args := []string{"--db", filepath.Join(home, "db"), "--directory", home, "--source-map", filepath.Join(home, "map"), "--identity-key", filepath.Join(home, "key"), "--alias-key", filepath.Join(home, "alias"), "--hermes-state", filepath.Join(home, "state"), "--graph", filepath.Join(home, "graph"), "--cache-root", filepath.Join(home, "cache"), "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--cohort-start-utc", "2026-08-25T00:00:00Z", "--cutoff-utc", "2026-12-02T00:00:00Z", "--complete", "--attest-unfiltered", "--codex-executable", filepath.Join(home, "fake"), "--codex-model", "synthetic-model"}
	if _, ok := parseAttributionRun(args); !ok {
		t.Fatal("one-time consent mode rejected at parse")
	}
	var out, diag bytes.Buffer
	if code := runAttributionRun(args, &out, &diag); code == 0 || !strings.Contains(out.String(), `"state":"consent_required"`) {
		t.Fatalf("missing consent code=%d out=%q diag=%q", code, out.String(), diag.String())
	}
	if _, err := os.Stat(filepath.Join(home, "cache")); !os.IsNotExist(err) {
		t.Fatal("created private state before consent")
	}
	if _, ok := parseAttributionRun(append(append([]string{}, args...), "--ack-codex-read-only-risk")); !ok {
		t.Fatal("legacy acknowledgement-only preparation rejected")
	}
	if _, ok := parseAttributionRun(append(append([]string{}, args...), "--reviewed-sha256", strings.Repeat("a", 64))); ok {
		t.Fatal("reviewed hash alone authorized run")
	}
	reviewed := append(append([]string{}, args...), "--reviewed-sha256", strings.Repeat("a", 64), "--ack-codex-read-only-risk")
	if _, ok := parseAttributionRun(reviewed); !ok {
		t.Fatal("explicit reviewed diagnostic rejected")
	}
	path, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"history":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	if code := runAttributionRun(args, &out, &diag); code == 0 || !strings.Contains(out.String(), `"state":"consent_required"`) {
		t.Fatalf("legacy consent authorized inference: code=%d out=%q", code, out.String())
	}
}
