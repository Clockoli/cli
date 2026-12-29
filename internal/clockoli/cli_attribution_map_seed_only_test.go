package clockoli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestAutomaticMapCursorDefersSeedOnlyClaudeDivergencePreservingCodex(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codex := filepath.Join(root, "codex", "sessions", "2026", "12", "01", "rollout.jsonl")
	claude := filepath.Join(root, "claude", "projects", "project", "session.jsonl")
	for _, p := range []string{codex, claude} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	codexData := `{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"codex-native"}}` + "\n" + `{"type":"event_msg","timestamp":"2026-12-01T10:00:01Z","payload":{"type":"user_message","message":"synthetic"}}` + "\n"
	if err := os.WriteFile(codex, []byte(codexData), 0600); err != nil {
		t.Fatal(err)
	}
	first := `{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"claude-a","message":{"role":"user"}}` + "\n"
	second := `{"type":"progress","sessionId":"claude-b"}` + "\n"
	if err := os.WriteFile(claude, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	progress := filepath.Join(root, "progress")
	allowed := map[string]bool{"codex\x00" + codex: true, "claude\x00" + claude: true}
	selected := map[string]bool{"codex": true, "claude": true}
	selectMap := func() (map[string]attributionsource.Entry, int, error) {
		return automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, nil, progress)
	}
	baseline, deferred, err := selectMap()
	if err != nil || deferred != 0 || len(baseline) != 2 || baseline[automaticSourceAlias("claude", claude)].NativeSessionID != "claude-a" {
		t.Fatalf("baseline: %+v %d %v", baseline, deferred, err)
	}
	f, err := os.OpenFile(claude, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(second)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal("fixture append failed")
	}
	info, err := os.Stat(claude)
	if err != nil {
		t.Fatal(err)
	}
	remaining := int64(32 << 20)
	_, _, err = automaticMapReadIncrement(context.Background(), progress, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: claude}, info, &remaining)
	if !errors.Is(err, errAutomaticUnsupportedNativeLayout) {
		t.Fatalf("seed-only divergence must be typed: %v", err)
	}
	got, deferred, err := selectMap()
	if err != nil || deferred != 1 || len(got) != 1 || got[automaticSourceAlias("codex", codex)].NativeSessionID != "codex-native" {
		t.Fatalf("Codex lost to seed-only divergence: %+v %d %v", got, deferred, err)
	}
	var checkpoint automaticMapCheckpoint
	if err := automaticMapLoad(automaticMapStatePath(progress, "claude\x00"+claude), &checkpoint); err != nil || checkpoint.Cursor.Offset >= info.Size() {
		t.Fatalf("unsupported source checkpointed: %+v %v", checkpoint, err)
	}
	if raw, err := os.ReadFile(claude); err != nil || string(raw) != first+second {
		t.Fatal("source modified")
	}
	// An explicitly empty ID is malformed, not a second native session.
	if err := os.WriteFile(claude, []byte(first+`{"type":"progress","sessionId":""}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	invalid, _, err := selectMap()
	if err == nil || invalid != nil || errors.Is(err, errAutomaticUnsupportedNativeLayout) {
		t.Fatalf("empty ID must hard fail: %+v %v", invalid, err)
	}
	if err := os.WriteFile(claude, []byte(first+`{"type":"progress","sessionId":"bad\u0000id"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	invalid, _, err = selectMap()
	if err == nil || invalid != nil || errors.Is(err, errAutomaticUnsupportedNativeLayout) {
		t.Fatalf("malformed seed must hard fail: %+v %v", invalid, err)
	}
	longID := strings.Repeat("b", 257)
	for _, line := range []string{
		`{"type":"progress","sessionId":"` + longID + `"}` + "\n",
		`{"type":"user","timestamp":"2026-12-01T10:00:02Z","sessionId":"` + longID + `","message":{"role":"user"}}` + "\n",
	} {
		if err := os.WriteFile(claude, []byte(first+line), 0600); err != nil {
			t.Fatal(err)
		}
		invalid, _, err := selectMap()
		if err == nil || invalid != nil || errors.Is(err, errAutomaticUnsupportedNativeLayout) {
			t.Fatalf("overlong ID must hard fail: %+v %v", invalid, err)
		}
	}
}
