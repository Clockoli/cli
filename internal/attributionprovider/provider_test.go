package attributionprovider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRejectsBeforeInvocation(t *testing.T) {
	p := Provider{Executable: filepath.Join(t.TempDir(), "missing"), Model: "synthetic-model"}
	r := Request{EvidenceID: "ev-1", Activity: "Review synthetic cache eviction behavior", Candidates: []Candidate{{ID: "task-1", Label: "Synthetic"}}}
	if _, err := p.Run(context.Background(), r); !errors.Is(err, ErrConsentRequired) {
		t.Fatalf("consent: %v", err)
	}
	r.Consent = true
	r.Candidates[0].ID = "../private"
	if _, err := p.Run(context.Background(), r); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ID: %v", err)
	}
	r.Candidates[0].ID = "task-1"
	r.Timeout = 20 * time.Second
	if _, err := p.Run(context.Background(), r); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing executable: %v", err)
	}
}

func TestNormalizeSafeTextKeepsUnicodeBoundaryAndStrictGate(t *testing.T) {
	got := NormalizeSafeText("  CI/CD\ncache\\preview éé  ", 23)
	if got != "CI CD cache preview é" || !safeText(got, 23, true) {
		t.Fatalf("normalized text was not valid: %q", got)
	}
	if InvalidReason(Request{EvidenceID: "ev-1", Activity: "review token", Candidates: []Candidate{{ID: "task-1", Label: got}}}) != "activity" {
		t.Fatal("normalization must not bypass sensitive-text rejection")
	}
}

func TestNormalizeSafeTextRejectsHiddenAbsolutePathAndURL(t *testing.T) {
	for _, input := range []string{"задача/Users/person/private", "look /home/person/private", "read https://example.invalid/private"} {
		if got := NormalizeSafeText(input, 400); got != "" {
			t.Fatal("source locator was rewritten into provider-visible words")
		}
	}
	if got := NormalizeSafeText("Build cache and preview", 400); got == "" {
		t.Fatal("safe task context was rejected")
	}
}

func TestInvalidReasonRejectsCodeLikeHistoricalContext(t *testing.T) {
	for _, activity := range []string{
		"Fix parser ```go func main() { return } ```",
		"Fix parser by changing `func parse()`",
		"Fix parser with x = 1",
		"Fix parser with [var] value",
	} {
		r := Request{EvidenceID: "event-1", Activity: activity, Candidates: []Candidate{{ID: "task-1", Label: "Fix parser"}}}
		if InvalidReason(r) != "activity" {
			t.Fatal("code-like historical context passed provider gate")
		}
	}
}

func TestStructuredMultipleAndAbstain(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		selections  int
		abstain     bool
		bad         bool
	}{
		{"multiple", `{"selections":["task-1","task-2"],"decision":"matched"}`, 2, false, false},
		{"no-task", `{"selections":[],"decision":"no_task"}`, 0, false, false},
		{"abstain", `{"selections":[],"decision":"abstain"}`, 0, true, false},
		{"invented", `{"selections":["task-9"],"decision":"matched"}`, 0, false, true},
		{"duplicate", `{"selections":["task-1","task-1"],"decision":"matched"}`, 0, false, true},
		{"conflict", `{"selections":["task-1"],"decision":"abstain"}`, 0, false, true},
		{"legacy", `{"selections":[],"abstain":true}`, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidates := []Candidate{{ID: "task-1", Label: "one"}, {ID: "task-2", Label: "two"}}
			quoted, err := json.Marshal(tc.reply)
			if err != nil {
				t.Fatal(err)
			}
			wire := `{"type":"item.completed","item":{"type":"agent_message","text":` + string(quoted) + `}}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":7,"output_tokens":3}}`
			got, err := decodeEvents([]byte(wire), candidates)
			if tc.bad {
				if !errors.Is(err, ErrInvalidOutput) {
					t.Fatalf("bad output: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if len(got.Selections) != tc.selections || got.Abstained != tc.abstain || got.InputTokens != 7 || got.OutputTokens != 3 {
				t.Fatalf("result: %+v", got)
			}
			if tc.name == "no-task" && got.Decision != DecisionNoTask || tc.name == "abstain" && got.Decision != DecisionAbstain || tc.name == "multiple" && got.Decision != DecisionMatched {
				t.Fatalf("decision: %+v", got)
			}
		})
	}
}

func TestJSONLRejectsToolCallsAndIncompleteOrContradictoryEvents(t *testing.T) {
	answer := `{"type":"item.completed","item":{"type":"agent_message","text":"{\"selections\":[],\"decision\":\"no_task\"}"}}`
	usage := `{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":2}}`
	for _, lines := range []string{
		answer + "\n" + usage + "\n" + `{"type":"item.completed","item":{"type":"command_execution"}}`,
		`{"type":"item.started","item":{"type":"command_execution"}}` + "\n" + answer + "\n" + usage,
		`{"type":"mystery"}` + "\n" + answer + "\n" + usage,
		usage + "\n" + answer,
		answer + "\n" + usage + "\n" + `{"type":"turn.failed"}`,
		answer + "\n" + usage + "\n" + `{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`,
		answer + "\n" + usage + "\n" + `{broken}`,
	} {
		if _, err := decodeEvents([]byte(lines), []Candidate{{ID: "task-1", Label: "One"}}); !errors.Is(err, ErrInvalidOutput) && !errors.Is(err, ErrFailed) {
			t.Fatalf("accepted invalid events: %v", err)
		}
	}
}

func TestCodexExecSyntheticContract(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires the Unix shell fixture")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "fake-codex")
	capture := filepath.Join(dir, "capture")
	// The fake never starts Codex or reads any real credentials or history.
	script := `#!/bin/sh
printf '%s\n' "$@" > "$CAPTURE.args"
env > "$CAPTURE.env"
pwd > "$CAPTURE.cwd"
cat > "$CAPTURE.stdin"
printf '%s\n' '{"type":"thread.started","thread_id":"synthetic"}' '{"type":"turn.started"}' '{"type":"item.completed","item":{"type":"agent_message","text":"{\"selections\":[\"task-1\"],\"decision\":\"matched\"}"}}' '{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":4}}'
`
	// No extra test env is injected into the child: capture path is passed as a
	// temporary HOME subpath and the script derives it from HOME.
	script = strings.ReplaceAll(script, "$CAPTURE", "$HOME/capture")
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "codex-link")
	if err := os.Symlink(exe, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("OPENAI_API_KEY", "synthetic-key")
	t.Setenv("CODEX_API_KEY", "synthetic-key")
	t.Setenv("CODEX_HOME", filepath.Join(dir, "unexpected-auth-home"))
	t.Setenv("TMPDIR", dir)
	r := Request{Consent: true, EvidenceID: "ev-1", Activity: "Inspect synthetic widget", Candidates: []Candidate{{ID: "task-1", Label: "Synthetic widget", Description: "Repair widget"}}, Timeout: 2 * time.Second}
	got, err := (Provider{Executable: alias, Model: "gpt-5.4-mini"}).Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if got.Decision != DecisionMatched || len(got.Selections) != 1 || got.Selections[0] != "task-1" || got.InputTokens != 11 || got.OutputTokens != 4 || got.Latency <= 0 {
		t.Fatalf("result: %+v", got)
	}
	args, err := os.ReadFile(capture + ".args")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"exec", "--model", "gpt-5.4-mini", "--sandbox", "read-only", "--config", "approval_policy=\"never\"", "--config", "forced_login_method=\"chatgpt\"", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--skip-git-repo-check", "--json", "--output-schema"}
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	if len(lines) != len(want)+4 || !equalStrings(lines[:len(want)], want) || lines[len(want)+1] != "--cd" || lines[len(lines)-1] != "-" {
		t.Fatalf("argv: %q", lines)
	}
	cwd, _ := os.ReadFile(capture + ".cwd")
	if strings.TrimSpace(string(cwd)) != lines[len(want)+2] || lines[len(want)+2] == "." {
		t.Fatalf("workspace: %q %q", cwd, lines)
	}
	env, _ := os.ReadFile(capture + ".env")
	for _, forbidden := range []string{"OPENAI_API_KEY=", "CODEX_API_KEY=", "CODEX_HOME=", "synthetic-key", "CAPTURE="} {
		if strings.Contains(string(env), forbidden) {
			t.Fatalf("inherited env: %s", forbidden)
		}
	}
	stdin, _ := os.ReadFile(capture + ".stdin")
	if !strings.Contains(string(stdin), `"evidence_id":"ev-1"`) || !strings.Contains(string(stdin), `"description":"Repair widget"`) || strings.Contains(string(stdin), "synthetic-key") {
		t.Fatal("invalid stdin")
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestInvalidModelBeforeInvocation(t *testing.T) {
	for _, model := range []string{"", "../other", "gpt 5", "--oss", "gpt/5", strings.Repeat("x", 65)} {
		_, err := (Provider{Executable: filepath.Join(t.TempDir(), "missing"), Model: model}).Run(context.Background(), Request{Consent: true, EvidenceID: "ev-1", Activity: "Inspect synthetic widget", Candidates: []Candidate{{ID: "task-1", Label: "One"}}})
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("model %q: %v", model, err)
		}
	}
}

func TestSandboxDocumentsHostileReadRisk(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires the Unix shell fixture")
	}
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	executable := filepath.Join(dir, "fake")
	if err := os.WriteFile(secret, []byte("FORBIDDEN_SENTINEL"), 0600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nIFS= read -r stolen < '" + secret + "'\nif [ \"$stolen\" = FORBIDDEN_SENTINEL ]; then exit 6; fi\n"
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := (Provider{Executable: executable, Model: "synthetic-model"}).Run(context.Background(), Request{Consent: true, EvidenceID: "ev-1", Activity: "Inspect synthetic widget", Candidates: []Candidate{{ID: "task-1", Label: "one"}}, Timeout: 2 * time.Second})
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("fake CLI should demonstrate readable file: %v", err)
	}
}

func TestBoundedExecutionAndSafeErrors(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires the Unix shell fixture")
	}
	for _, tc := range []struct {
		name, script string
		timeout      time.Duration
		want         error
	}{
		{"timeout", "#!/bin/sh\nwhile :; do :; done\n", 300 * time.Millisecond, context.DeadlineExceeded},
		{"stderr", "#!/bin/sh\necho PRIVATE_PATH >&2\nexit 3\n", time.Second, ErrFailed},
		{"output", "#!/bin/sh\nwhile :; do printf '%s\\n' abcdefghijklmnopqrstuvwxyz; done\n", time.Second, ErrInvalidOutput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "fake")
			if err := os.WriteFile(exe, []byte(tc.script), 0700); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			_, err := (Provider{Executable: exe, Model: "synthetic-model"}).Run(context.Background(), Request{Consent: true, EvidenceID: "ev-1", Activity: "Inspect synthetic widget", Candidates: []Candidate{{ID: "task-1", Label: "synthetic"}}, Timeout: tc.timeout})
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "PRIVATE_PATH") || strings.Contains(err.Error(), exe) {
				t.Fatalf("unsafe error: %v", err)
			}
			if time.Since(start) > 3*time.Second {
				t.Fatalf("did not terminate promptly: %s", time.Since(start))
			}
		})
	}
}

func TestSyntheticAuthFileReadableWithoutCopy(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires the Unix shell fixture")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	authDir := filepath.Join(home, ".codex")
	if err := os.Mkdir(authDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "auth.json"), []byte("synthetic-only\n"), 0600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "fake")
	script := `#!/bin/sh
IFS= read -r auth < "$HOME/.codex/auth.json"
[ "$auth" = synthetic-only ] || exit 7
exit 8
`
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := (Provider{Executable: exe, Model: "synthetic-model"}).Run(context.Background(), Request{Consent: true, EvidenceID: "ev-1", Activity: "Inspect synthetic widget", Candidates: []Candidate{{ID: "task-1", Label: "one"}}, Timeout: 2 * time.Second})
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("fake CLI should demonstrate readable synthetic auth: %v", err)
	}
}
