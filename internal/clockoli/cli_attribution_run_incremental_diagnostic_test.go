package clockoli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A partial-reuse run must not print a filesystem error's private cache path.
// The fake executable also proves that this failure precedes a second call.
func TestAttributionRunIncrementalSubsetCachePermissionHidesPath(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS fake Codex adapter")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	private := filepath.Join(home, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, body string) string {
		t.Helper()
		path := filepath.Join(private, name)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	journal := put("source.jsonl", `{"type":"session_meta","timestamp":"2026-11-20T00:00:00Z","payload":{"id":"synthetic","source":"cli","git":{"repository_url":"https://github.com/acme/foo.git"}}}`+"\n"+`{"type":"response_item","timestamp":"2026-11-20T00:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title in foo"}]}}`+"\n")
	sourceMap, _ := json.Marshal(map[string]any{"C1": map[string]any{"agent": "codex", "source_path": journal}})
	state := filepath.Join(private, "sealed.sqlite")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cache", "store"} {
		if err := os.Mkdir(filepath.Join(private, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(private, "fake-codex")
	args := []string{"attribution", "run", "--db", filepath.Join(private, "store", "activity.sqlite"), "--directory", timeExport(t), "--source-map", put("map.json", string(sourceMap)), "--identity-key", put("identity.key", "synthetic-identity-key"), "--alias-key", put("alias.key", "synthetic-alias-key"), "--hermes-state", state, "--graph", put("graph.json", `{"nodes":[],"edges":[]}`), "--cache-root", filepath.Join(private, "cache"), "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--cohort-start-utc", "2026-08-25T00:00:00.000Z", "--cutoff-utc", "2026-12-02T00:00:00.000Z", "--complete", "--attest-unfiltered", "--provider", "codex", "--codex-executable", exe, "--codex-model", "synthetic-model"}
	run := func(argv []string) (int, string, string) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(argv, &out, &diag)
		return code, out.String(), diag.String()
	}
	review := append(append([]string{}, args...), "--ack-codex-read-only-risk")
	if code, out, diag := run(review); code != 1 || !strings.Contains(out, `"state":"review_required"`) {
		t.Fatalf("initial preparation code=%d out=%q diag=%q", code, out, diag)
	}
	drafts, err := filepath.Glob(filepath.Join(private, "cache", "*", "port", "batch", "provider-input-draft-v4.json"))
	if err != nil || len(drafts) != 1 {
		t.Fatalf("initial draft count=%d err=%v", len(drafts), err)
	}
	readCases := func(path string) []string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var draft struct {
			Cases []struct {
				ID string `json:"case_id"`
			} `json:"cases"`
		}
		if err := json.Unmarshal(raw, &draft); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(draft.Cases))
		for _, c := range draft.Cases {
			ids = append(ids, c.ID)
		}
		return ids
	}
	initial := readCases(drafts[0])
	if len(initial) != 1 {
		t.Fatalf("expected one initial case, got %d", len(initial))
	}
	answer, _ := json.Marshal(map[string]any{"results": []map[string]any{{"case_id": initial[0], "selected_task_ids": []string{}, "confidence": "high", "reason_code": "unrelated"}}})
	quoted, _ := json.Marshal(string(answer))
	script := fmt.Sprintf("#!/bin/sh\nprintf x >> %q\ncat > /dev/null\nprintf '%%s\\n' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":%s}}' '{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":23,\"output_tokens\":7}}'\n", filepath.Join(private, "calls"), quoted)
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	consentPath, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := attributionHistoryConsent(consentPath, true); err != nil || !ok {
		t.Fatalf("grant consent: %v", err)
	}
	if code, out, diag := run(args); code != 0 || !strings.Contains(out, `"state":"complete"`) {
		t.Fatalf("first run code=%d out=%q diag=%q", code, out, diag)
	}
	f, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"response_item","timestamp":"2026-11-20T00:00:04Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Review private task title in foo"}]}}` + "\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if code, out, diag := run(review); code != 1 || !strings.Contains(out, `"state":"review_required"`) {
		t.Fatalf("append preparation code=%d out=%q diag=%q", code, out, diag)
	}
	drafts, err = filepath.Glob(filepath.Join(private, "cache", "*", "port", "batch", "provider-input-draft-v4.json"))
	if err != nil || len(drafts) != 2 {
		t.Fatalf("append draft count=%d err=%v", len(drafts), err)
	}
	var newWorkspace string
	for _, draft := range drafts {
		if len(readCases(draft)) == 2 {
			newWorkspace = filepath.Dir(filepath.Dir(filepath.Dir(draft)))
		}
	}
	if newWorkspace == "" {
		t.Fatal("append did not produce two cases for partial reuse")
	}
	port := filepath.Join(private, "cache", ".incremental-batches-v1", filepath.Base(newWorkspace))
	wirePath := filepath.Join(port, "batch", "provider-wire-stdin.txt")
	if info, err := os.Stat(wirePath); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("partial-reuse subset wire not created: %v", err)
	}
	// Keep the sealed subset intact, but make its parent unwritable. The next
	// attempt to create the subset workspace fails in incrementalPrivateDir with
	// an os.Mkdir error that actually contains the private absolute path.
	if err := os.Rename(port, filepath.Join(private, "retained-subset")); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(port)
	if err := os.Chmod(parent, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0700) })
	code, out, diag := run(args)
	if code != 1 || !strings.Contains(out, `"state":"partial"`) || !strings.Contains(diag, "Incremental case validation incomplete") || strings.Contains(diag, port) || strings.Contains(diag, private) {
		t.Fatalf("incremental cache failure code=%d out=%q diag=%q", code, out, diag)
	}
	if calls, err := os.ReadFile(filepath.Join(private, "calls")); err != nil || string(calls) != "x" {
		t.Fatalf("cache failure reinvoked fake provider: calls=%q err=%v", calls, err)
	}
	if _, err := os.Stat(port); !os.IsNotExist(err) {
		t.Fatalf("blocked subset workspace was created: %v", err)
	}
}
