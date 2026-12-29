package attributionsource

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestBoundedCodexInvocationProvenance(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "identity")
	if err := os.WriteFile(key, []byte("test-key"), 0600); err != nil {
		t.Fatal(err)
	}
	inventory := map[string]Entry{}
	const task = "You are a bounded task-attribution classifier, not a coding agent. Clockoli Phase 4 attribution evaluation"
	const commit = "Write a Git commit message for the supplied changes."
	for _, test := range []struct{ name, source, origin, thread, cwd, prompt string }{
		{"desktop", "vscode", "Codex Desktop", "user", "/work/clockoli-cli", task},
		{"pasted", "vscode", "Codex Desktop", "user", "/work/clockoli-automatic-replay", commit},
		{"developer", "exec", "codex_exec", "", "/work/clockoli-attribution-development", task},
		{"provider", "exec", "codex_exec", "", "/tmp/clockoli-attribution-1234567", task},
		{"evaluation", "exec", "codex_exec", "", "/tmp/clockoli-automatic-replay/evaluation", "Evaluate these pairs"},
		{"legacyExec", "exec", "codex_exec", "", "", attributionprovider.BatchPreamble + "{}"},
		{"humanCopy", "vscode", "Codex Desktop", "user", "/work/clockoli", attributionprovider.BatchPreamble + "{}"},
		{"generated", "vscode", "air-plugin:phpstorm", "", "/work/project", commit},
	} {
		p := filepath.Join(dir, test.name+".jsonl")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		enc := json.NewEncoder(f)
		if test.name == "generated" {
			if err := enc.Encode(map[string]any{"timestamp": "2026-12-01T09:59:59Z", "type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]string{"type": "input_text", "text": "# AGENTS.md instructions for test"}}}}); err != nil {
				t.Fatal(err)
			}
		}
		for _, rec := range []map[string]any{
			{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]string{"type": "input_text", "text": test.prompt}}}},
			{"type": "session_meta", "payload": map[string]string{"originator": test.origin, "source": test.source, "cwd": test.cwd, "thread_source": test.thread}},
		} {
			rec["timestamp"] = "2026-12-01T10:00:00Z"
			if err := enc.Encode(rec); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		inventory[test.name] = Entry{Agent: "codex", SourcePath: p}
	}
	data, err := json.Marshal(inventory)
	if err != nil {
		t.Fatal(err)
	}
	m := filepath.Join(dir, "map")
	if err = os.WriteFile(m, data, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := Build(context.Background(), Config{SourceMap: m, IdentityKey: key, Output: filepath.Join(dir, "index"), TitlesOutput: filepath.Join(dir, "titles"), CohortStartUTC: "2026-12-01T00:00:00Z", CutoffUTC: "2026-12-02T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Counts["requests_codex"] != 5 || result.Counts["excluded_clockoli_invocation"] != 3 || result.Counts["excluded_ide_commit_template"] != 1 {
		t.Fatal(result.Counts)
	}
}

func TestIDEContextAndCommitTemplatesRequireNativeProvenance(t *testing.T) {
	texts := []string{"<environment_context>\n<cwd>/work/project</cwd>\n</environment_context>", "Write a Git commit message for the supplied changes.\nExample diff", "context: renderer=air.sessionNotes. Example host event", "Make the release reproducible", "Write a Git commit message for the supplied changes.\nUser-requested follow-up"}
	for _, tc := range []struct {
		source, origin, thread string
		generated              bool
	}{
		{"vscode", "air-plugin:phpstorm", "", true},
		{"vscode", "air-plugin:phpstorm", "user", false},
		{"vscode", "Codex Desktop", "user", false},
	} {
		got := InvocationMask([]map[string]any{{"source": tc.source, "originator": tc.origin, "thread_source": tc.thread}}, texts)
		if got[0] || got[1] != tc.generated || got[2] != tc.generated || got[3] || got[4] {
			t.Fatalf("invocation mask: %+v %+v", tc, got)
		}
	}
}
