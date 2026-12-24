package clockoli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReconcilePagedCodexCollectionCompletesBeforeInference(t *testing.T) {
	directory := timeExport(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	var out, diag bytes.Buffer
	if code := Run([]string{"attribution", "init", "--db", db}, &out, &diag); code != 0 {
		t.Fatalf("init: %d", code)
	}
	source := filepath.Join(private, "source.jsonl")
	var lines strings.Builder
	lines.WriteString(`{"type":"session_meta","timestamp":"2026-08-26T08:20:00Z","payload":{"id":"session","source":"cli"}}` + "\n")
	for i := 0; i < 10002; i++ {
		lines.WriteString(fmt.Sprintf(`{"type":"unknown","timestamp":"2026-08-26T08:20:01Z","payload":{"ordinal":%d}}`, i) + "\n")
	}
	lines.WriteString(`{"type":"response_item","timestamp":"2026-08-26T08:20:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title"}]}}` + "\n")
	if err := os.WriteFile(source, []byte(lines.String()), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	args := []string{"attribution", "reconcile", "--db", db, "--directory", directory, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	code := Run(args, &out, &diag)
	var report struct {
		State     string `json:"state"`
		Reason    string `json:"reason"`
		Decisions int    `json:"decisions"`
	}
	if json.Unmarshal(out.Bytes(), &report) != nil || code != 0 || report.State != "complete" || report.Decisions != 1 {
		t.Fatalf("paged source: exit=%d state=%s reason=%s decisions=%d", code, report.State, report.Reason, report.Decisions)
	}
}
