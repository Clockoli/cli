package clockoli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestReconcileCodexRequiresExplicitOptInAndModel(t *testing.T) {
	root := t.TempDir()
	base := []string{"--db", filepath.Join(root, "activity.sqlite"), "--directory", filepath.Join(root, "snapshot"), "--source", filepath.Join(root, "codex.jsonl"), "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "codex"}
	good := append(append([]string{}, base...), "--codex-executable", filepath.Join(root, "bin", "codex"), "--codex-model", "gpt-6.2-sol", "--task-allowlist", filepath.Join(root, "authorized.json"), "--ack-codex-read-only-risk")
	if v, ok := parseReconcile(good); !ok || v.codexExecutable != filepath.Join(root, "bin", "codex") || v.codexModel != "gpt-6.2-sol" {
		t.Fatal("explicit Codex opt-in rejected")
	}
	for _, args := range [][]string{
		base,
		append(append([]string{}, base...), "--codex-executable", filepath.Join(root, "bin", "codex"), "--codex-model", "gpt-6.2-sol"),
		append(append([]string{}, base...), "--codex-executable", filepath.Join(root, "bin", "codex"), "--codex-model", "gpt-6.2-sol", "--ack-codex-read-only-risk"),
		append(append([]string{}, base...), "--codex-executable", filepath.Join(root, "bin", "codex"), "--ack-codex-read-only-risk"),
		append(append([]string{}, base...), "--codex-executable", "codex", "--codex-model", "gpt-6.2-sol", "--ack-codex-read-only-risk"),
		append(append([]string{}, base...), "--codex-executable", filepath.Join(root, "bin", "codex"), "--codex-model", "../../unsafe", "--ack-codex-read-only-risk"),
		append(append([]string{}, base...), "--codex-executable", filepath.Join(root, "bin", "codex"), "--codex-model", "gpt-6.2-sol", "--ack-codex-read-only-risk", "--provider", "test"),
	} {
		if _, ok := parseReconcile(args); ok {
			t.Fatal("unsafe provider selection accepted")
		}
	}
}

func TestReconcileCodexAllowlistRejectsUnauthorizedTasks(t *testing.T) {
	snapshot, err := clockolitime.LoadDirectory(timeExport(t), "tester", clockolitime.Complete)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "allowed.json")
	for _, tc := range []struct {
		name, data string
		valid      bool
	}{
		{"known", fmt.Sprintf(`{"urls":[%q]}`, syntheticTimeURL), true},
		{"unknown", `{"urls":["https://github.com/acme/foo/issues/999"]}`, false},
		{"duplicate", fmt.Sprintf(`{"urls":[%q,%q]}`, syntheticTimeURL, syntheticTimeURL), false},
		{"extra_field", fmt.Sprintf(`{"urls":[%q],"labels":[]}`, syntheticTimeURL), false},
		{"empty", `{"urls":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			allowed, err := loadReconcileTaskAllowlist(path, snapshot)
			if tc.valid != (err == nil) || tc.valid && !allowed[syntheticTimeURL] {
				t.Fatal("allowlist validation mismatch")
			}
		})
	}
}
