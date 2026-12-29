package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestReconcileCodexSubprocessCacheAndUsage(t *testing.T) {
	dir := timeExport(t)
	// Import the whole two-task snapshot, but offer only one authorized task
	// to the model. The other task must never enter the stdin payload.
	monthly := filepath.Join(dir, "times", "2026-08", "tester.jsonl")
	original, err := os.ReadFile(monthly)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(original), &record); err != nil {
		t.Fatal(err)
	}
	otherURL := "https://github.com/acme/foo/issues/124"
	otherID := "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	record["id"] = otherID
	item := record["work_item"].(map[string]any)
	item["id"], item["url"], item["title"] = "url:"+otherURL, otherURL, "Unauthorized private title"
	second, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(monthly, append(original, append(second, '\n')...), 0600); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(dir, ".clockoli", "tasks.json")
	indexBytes, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	var index map[string]any
	if err := json.Unmarshal(indexBytes, &index); err != nil {
		t.Fatal(err)
	}
	index["tasks"].(map[string]any)[otherURL] = map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{otherID}}
	indexBytes, err = json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexPath, indexBytes, 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	store, err := activitystore.Open(context.Background(), activitystore.Options{DBPath: db, ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(private, "history.jsonl")
	lines := `{"type":"session_meta","timestamp":"2026-08-26T08:20:00Z","payload":{"id":"session","source":"cli"}}` + "\n" + `{"type":"response_item","timestamp":"2026-08-26T08:20:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title"}]}}` + "\n"
	lines += `{"type":"response_item","timestamp":"2026-08-26T08:20:03Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title secret"}]}}` + "\n"
	lines += `{"type":"response_item","timestamp":"2026-08-26T08:20:04Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"private"}]}}` + "\n"
	if err := os.WriteFile(source, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}
	invoked := filepath.Join(private, "args")
	stdin := filepath.Join(private, "stdin")
	exe := filepath.Join(private, "codex")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\ncat > %q\nprintf '%%s\\n' '{\"type\":\"thread.started\"}' '{\"type\":\"turn.started\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{\\\"selections\\\":[],\\\"decision\\\":\\\"no_task\\\"}\"}}' '{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":23,\"output_tokens\":7}}'\n", invoked, stdin)
	if runtime.GOOS == "windows" {
		// Reuse this test binary as a native executable with an isolated stdin.
		exe = filepath.Join(private, "synthetic-codex.exe")
		current, e := os.Executable()
		if e != nil {
			t.Fatal(e)
		}
		data, e := os.ReadFile(current)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(exe, data, 0700); e != nil {
			t.Fatal(e)
		}
	} else if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	allowlist := filepath.Join(private, "authorized.json")
	if err := os.WriteFile(allowlist, []byte(fmt.Sprintf(`{"urls":[%q]}`, syntheticTimeURL)), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"attribution", "reconcile", "--db", db, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "codex", "--codex-executable", exe, "--codex-model", "gpt-6.2-sol", "--task-allowlist", allowlist, "--ack-codex-read-only-risk"}
	run := func() (int, map[string]any) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(args, &out, &diag)
		if strings.Contains(out.String()+diag.String(), source) || strings.Contains(out.String()+diag.String(), "private task") || strings.Contains(out.String()+diag.String(), dir) {
			t.Fatal("private context reached CLI output")
		}
		var report map[string]any
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatalf("invalid report: code=%d: %v", code, err)
		}
		return code, report
	}
	if code, r := run(); code != 0 || r["state"] != "complete" || r["provider_calls"] != float64(1) || r["input_tokens"] != float64(23) || r["output_tokens"] != float64(7) || r["decisions"] != float64(3) || r["unsafe_abstained"] != float64(1) || r["relevance_abstained"] != float64(1) {
		t.Fatalf("initial run: code=%d result=%v", code, r)
	}
	argv, err := os.ReadFile(invoked)
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--sandbox\nread-only\n", "--ephemeral\n", "--model\ngpt-6.2-sol\n", "--config\nforced_login_method=\"chatgpt\"\n", "--json\n"} {
		if !strings.Contains(string(argv), flag) {
			t.Fatalf("missing Codex option %q", flag)
		}
	}
	prompt, err := os.ReadFile(stdin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(prompt, []byte("Fix private task title")) || bytes.Contains(prompt, []byte("Fix private task title secret")) || bytes.Contains(prompt, []byte(source)) || bytes.Contains(prompt, []byte(syntheticTimeURL)) || bytes.Contains(prompt, []byte("Unauthorized private title")) || bytes.Contains(prompt, []byte(otherURL)) {
		t.Fatal("unsafe or missing sanitized stdin context")
	}
	if code, r := run(); code != 0 || r["state"] != "complete" || r["provider_calls"] != float64(0) || r["cached"] != float64(3) {
		t.Fatalf("cached rerun: code=%d result=%v", code, r)
	}
	if next, err := os.ReadFile(invoked); err != nil || !bytes.Equal(next, argv) {
		t.Fatal("provider called on cached rerun")
	}
}
