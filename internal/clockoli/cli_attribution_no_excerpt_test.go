package clockoli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestReconcileCodexNoSelectedExcerptPreservesSourceOrderAndAbstains(t *testing.T) {
	dir := timeExport(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	source := filepath.Join(t.TempDir(), "fenced.jsonl")
	lines := []string{
		`{"type":"session_meta","timestamp":"2026-08-26T08:20:00Z","payload":{"id":"session","source":"cli"}}`,
		`{"type":"event_msg","timestamp":"2026-08-26T08:20:01Z","payload":{"type":"task_started","turn_id":"first"}}`,
		`{"type":"event_msg","timestamp":"2026-08-26T08:20:02Z","payload":{"type":"user_message","message":"~~~go\nPRIVATE-CANARY()\n~~~"}}`,
		`{"type":"response_item","timestamp":"2026-08-26T08:20:03Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"~~~go\nPRIVATE-CANARY()\n~~~"}]}}`,
		`{"type":"event_msg","timestamp":"2026-08-26T08:20:04Z","payload":{"type":"task_complete","turn_id":"first"}}`,
		`{"type":"event_msg","timestamp":"2026-08-26T08:20:05Z","payload":{"type":"task_started","turn_id":"second"}}`,
		`{"type":"response_item","timestamp":"2026-08-26T08:20:06Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title"}]}}`,
		`{"type":"event_msg","timestamp":"2026-08-26T08:20:07Z","payload":{"type":"task_complete","turn_id":"second"}}`,
	}
	if err := os.WriteFile(source, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	provider := &attributionprovider.TestProvider{}
	prior := reconciliationTestRunner
	reconciliationTestRunner = provider
	defer func() { reconciliationTestRunner = prior }()
	call := func(args []string) (int, map[string]any) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(args, &out, &diag)
		if strings.Contains(out.String()+diag.String(), "PRIVATE-CANARY") || strings.Contains(out.String()+diag.String(), "Fix private") || strings.Contains(out.String()+diag.String(), source) {
			t.Fatal("private source content leaked in CLI output")
		}
		var report map[string]any
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return code, report
	}
	if code, report := call(args); code != 0 || report["state"] != "complete" || report["indexed"] != float64(1) || report["decisions"] != float64(3) || report["abstained"] != float64(3) || report["provider_calls"] != float64(1) || provider.Invocations() != 1 {
		t.Fatalf("initial code=%d report=%v calls=%d", code, report, provider.Invocations())
	}
	if code, report := call(args); code != 0 || report["cached"] != float64(3) || provider.Invocations() != 1 {
		t.Fatalf("unchanged code=%d report=%v calls=%d", code, report, provider.Invocations())
	}
	preview := []string{"attribution", "preview", "--db", db, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123"}
	if code, report := call(preview); code != 0 || report["decisions"] != float64(3) || report["abstained"] != float64(3) {
		t.Fatalf("preview code=%d report=%v", code, report)
	}
	for _, path := range []string{db, db + "-wal"} {
		if data, err := os.ReadFile(path); err == nil && bytes.Contains(data, []byte("PRIVATE-CANARY")) {
			t.Fatal("fenced code persisted in attribution store")
		}
	}
}
