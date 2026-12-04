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
	p := Provider{Executable: filepath.Join(t.TempDir(), "missing")}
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

func TestSandboxRejectsHostileRead(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt-specific")
	}
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	executable := filepath.Join(dir, "fake")
	if err := os.WriteFile(secret, []byte("FORBIDDEN_SENTINEL"), 0600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nIFS= read -r stolen < '" + secret + "'\nif [ \"$stolen\" = FORBIDDEN_SENTINEL ]; then exit 6; fi\nprintf '%s\\n' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{\\\"selections\\\":[],\\\"abstain\\\":true}\"}}' '{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":0,\"output_tokens\":0}}'\n"
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := (Provider{Executable: executable}).Run(context.Background(), Request{Consent: true, EvidenceID: "ev-1", Activity: "Inspect synthetic widget", Candidates: []Candidate{{ID: "task-1", Label: "one"}}, Timeout: 2 * time.Second})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unsafe execution enabled: %v", err)
	}
}

func TestBoundedExecutionAndSafeErrors(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt-specific")
	}
	for _, tc := range []struct {
		name, script string
		timeout      time.Duration
		want         error
	}{
		{"timeout", "#!/bin/sh\nwhile :; do :; done\n", 300 * time.Millisecond, ErrUnavailable},
		{"stderr", "#!/bin/sh\necho PRIVATE_PATH >&2\nexit 3\n", time.Second, ErrUnavailable},
		{"output", "#!/bin/sh\nwhile :; do printf '%s\\n' abcdefghijklmnopqrstuvwxyz; done\n", time.Second, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "fake")
			if err := os.WriteFile(exe, []byte(tc.script), 0700); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			_, err := (Provider{Executable: exe}).Run(context.Background(), Request{Consent: true, EvidenceID: "ev-1", Activity: "Inspect synthetic widget", Candidates: []Candidate{{ID: "task-1", Label: "synthetic"}}, Timeout: tc.timeout})
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "PRIVATE_PATH") || strings.Contains(err.Error(), exe) {
				t.Fatalf("unsafe error: %v", err)
			}
			if time.Since(start) > 3*time.Second {
				t.Fatalf("did not terminate promptly: %s", time.Since(start))
			}
		})
	}
}

func TestSyntheticAuthFileRemainsReadableWithoutCopy(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt-specific")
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
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"{\"selections\":[],\"abstain\":true}"}}' '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
`
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := (Provider{Executable: exe}).Run(context.Background(), Request{Consent: true, EvidenceID: "ev-1", Activity: "Inspect synthetic widget", Candidates: []Candidate{{ID: "task-1", Label: "one"}}, Timeout: 2 * time.Second})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("synthetic auth must not be exposed: %v", err)
	}
}
