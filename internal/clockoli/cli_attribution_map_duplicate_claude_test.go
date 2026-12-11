package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/attributionsource"
)

func TestAutomaticMapDefersDuplicateClaudeNativeAcrossPhysicalFiles(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codex := filepath.Join(root, "codex", "sessions", "2026", "12", "01", "rollout.jsonl")
	claude := []string{
		filepath.Join(root, "claude", "projects", "project", "first.jsonl"),
		filepath.Join(root, "claude", "projects", "project", "second.jsonl"),
		filepath.Join(root, "claude", "projects", "project", "independent.jsonl"),
	}
	for _, path := range append([]string{codex}, claude...) {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(codex, []byte(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"codex-native"}}`+"\n"+`{"type":"event_msg","timestamp":"2026-12-01T10:00:01Z","payload":{"type":"user_message","message":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for i, path := range claude {
		native := "shared"
		if i == 2 {
			native = "independent"
		}
		body := `{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"` + native + `","message":{"role":"user","content":"synthetic"}}` + "\n"
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	allowed := map[string]bool{"codex\x00" + codex: true}
	for _, path := range claude {
		allowed["claude\x00"+path] = true
	}
	got, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"codex": true, "claude": true}, 32, allowed, 0, func(attributionsource.Entry) (bool, error) { return false, nil }, filepath.Join(root, "progress"))
	if err != nil || deferred != 2 || len(got) != 2 {
		t.Fatalf("both ambiguous physical sources must defer while independent sources survive: entries=%d deferred=%d err=%v", len(got), deferred, err)
	}
	if got[automaticSourceAlias("codex", codex)].NativeSessionID != "codex-native" || got[automaticSourceAlias("claude", claude[2])].NativeSessionID != "independent" {
		t.Fatal("independent native identities were not retained")
	}
	for _, path := range claude[:2] {
		if _, ok := got[automaticSourceAlias("claude", path)]; ok {
			t.Fatal("ambiguous physical Claude source entered the selected map")
		}
	}
	strict, _, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"codex": true, "claude": true}, 0, allowed, 0, nil, "")
	if err == nil || strict != nil {
		t.Fatal("strict source map must reject duplicate native ownership")
	}
}
