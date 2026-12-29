package clockoli

import (
	"bytes"

	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestReconcileCodexEchoDoesNotBlockOrDuplicateInference(t *testing.T) {
	dir := timeExport(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	source := filepath.Join(t.TempDir(), "echo.jsonl")
	lines := []string{
		`{"type":"session_meta","timestamp":"2026-08-26T08:20:00Z","payload":{"id":"session","source":"cli"}}`,
		`{"type":"event_msg","timestamp":"2026-08-26T08:20:01Z","payload":{"type":"task_started","turn_id":"turn"}}`,
		`{"type":"event_msg","timestamp":"2026-08-26T08:20:02Z","payload":{"type":"user_message","message":"Fix private task title"}}`,
		`{"type":"response_item","timestamp":"2026-08-26T08:20:03Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title"}]}}`,
		`{"type":"event_msg","timestamp":"2026-08-26T08:20:04Z","payload":{"type":"task_complete","turn_id":"turn"}}`,
	}
	if err := os.WriteFile(source, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	provider := &attributionprovider.TestProvider{}
	prior := reconciliationTestRunner
	reconciliationTestRunner = provider
	defer func() { reconciliationTestRunner = prior }()
	call := func() (int, string) {
		var out, diag bytes.Buffer
		code := Run(args, &out, &diag)
		if strings.Contains(out.String()+diag.String(), "Fix private") || strings.Contains(out.String()+diag.String(), source) {
			t.Fatal("private output")
		}
		return code, out.String()
	}
	if code, out := call(); code != 0 || !strings.Contains(out, `"decisions":2`) || provider.Invocations() != 1 {
		t.Fatalf("echo: code=%d output=%s calls=%d", code, out, provider.Invocations())
	}
	if code, out := call(); code != 0 || !strings.Contains(out, `"cached":2`) || provider.Invocations() != 1 {
		t.Fatalf("echo replay: code=%d output=%s calls=%d", code, out, provider.Invocations())
	}

}
