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

func TestAttributionRunConsentedCodexEndToEnd(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS fake Codex adapter")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	export := timeExport(t)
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
	dbState, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbState.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer)`); err != nil {
		t.Fatal(err)
	}
	if err := dbState.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cache", "store"} {
		if err := os.Mkdir(filepath.Join(private, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(private, "fake-codex")
	args := []string{"attribution", "run", "--db", filepath.Join(private, "store", "activity.sqlite"), "--directory", export, "--source-map", put("map.json", string(sourceMap)), "--identity-key", put("identity.key", "synthetic-identity-key"), "--alias-key", put("alias.key", "synthetic-alias-key"), "--hermes-state", state, "--graph", put("graph.json", `{"nodes":[],"edges":[]}`), "--cache-root", filepath.Join(private, "cache"), "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--cohort-start-utc", "2026-08-25T00:00:00.000Z", "--cutoff-utc", "2026-12-02T00:00:00.000Z", "--complete", "--attest-unfiltered", "--provider", "codex", "--codex-executable", exe, "--codex-model", "synthetic-model"}
	run := func(argv []string) (int, string, string) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(argv, &out, &diag)
		return code, out.String(), diag.String()
	}
	if code, out, diag := run(args); code != 1 || !strings.Contains(out, `"state":"consent_required"`) {
		t.Fatalf("before consent code=%d out=%q diag=%q", code, out, diag)
	}
	if entries, err := os.ReadDir(filepath.Join(private, "cache")); err != nil || len(entries) != 0 {
		t.Fatal("pre-consent preparation touched cache")
	}
	reviewed := append(append([]string{}, args...), "--ack-codex-read-only-risk")
	if code, out, diag := run(reviewed); code != 1 || !strings.Contains(out, `"state":"review_required"`) {
		t.Fatalf("diagnostic prep code=%d out=%q diag=%q", code, out, diag)
	}
	drafts, err := filepath.Glob(filepath.Join(private, "cache", "*", "port", "batch", "provider-input-draft-v4.json"))
	if err != nil || len(drafts) != 1 {
		t.Fatalf("draft count=%d err=%v", len(drafts), err)
	}
	raw, err := os.ReadFile(drafts[0])
	if err != nil {
		t.Fatal(err)
	}
	var draft struct {
		Cases []struct {
			ID string `json:"case_id"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &draft); err != nil || len(draft.Cases) == 0 {
		t.Fatalf("draft cases=%d err=%v", len(draft.Cases), err)
	}
	decisions := make([]map[string]any, 0, len(draft.Cases))
	for _, c := range draft.Cases {
		decisions = append(decisions, map[string]any{"case_id": c.ID, "selected_task_ids": []string{}, "confidence": "high", "reason_code": "unrelated"})
	}
	answer, _ := json.Marshal(map[string]any{"results": decisions})
	quoted, _ := json.Marshal(string(answer))
	script := fmt.Sprintf("#!/bin/sh\nprintf x >> %q\ncat > %q\nprintf '%%s\\n' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":%s}}' '{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":23,\"output_tokens\":7}}'\n", filepath.Join(private, "calls"), filepath.Join(private, "stdin"), quoted)
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	path, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := attributionHistoryConsent(path, true); err != nil || !ok {
		t.Fatalf("grant: %v", err)
	}
	for pass := 0; pass < 2; pass++ {
		code, out, diag := run(args)
		expectedCalls := 1 - pass
		if code != 0 || !strings.Contains(out, `"state":"complete"`) || !strings.Contains(out, fmt.Sprintf(`"provider_calls":%d`, expectedCalls)) {
			t.Fatalf("pass=%d code=%d out=%q diag=%q", pass, code, out, diag)
		}
	}
	if calls, err := os.ReadFile(filepath.Join(private, "calls")); err != nil || string(calls) != "x" {
		t.Fatal("fake Codex invocation count != 1")
	}
	wirePath := filepath.Join(filepath.Dir(drafts[0]), "provider-wire-stdin.txt")
	wire, err := os.ReadFile(wirePath)
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := os.ReadFile(filepath.Join(private, "stdin"))
	if err != nil || !bytes.Equal(stdin, wire) {
		t.Fatal("fake executable did not receive exact provider wire")
	}
	db, err := sql.Open("sqlite", filepath.Join(private, "store", "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var usage int
	if err := db.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-model'`).Scan(&usage); err != nil || usage != 1 {
		t.Fatalf("durable usage=%d err=%v", usage, err)
	}
	// Even a failed local read with a path supplied by the caller must not
	// expose the path through CLI diagnostics or turn into another provider call.
	missing := filepath.Join(private, "secret-source-map-not-present.json")
	badArgs := append([]string{}, args...)
	for i := range badArgs {
		if badArgs[i] == "--source-map" {
			badArgs[i+1] = missing
			break
		}
	}
	if code, _, diag := run(badArgs); code != 1 || !strings.Contains(diag, "Selected source map invalid") || strings.Contains(diag, missing) {
		t.Fatalf("unsafe failure diagnostics: code=%d diag=%q", code, diag)
	}
	if calls, err := os.ReadFile(filepath.Join(private, "calls")); err != nil || string(calls) != "x" {
		t.Fatal("path-bearing failure invoked provider")
	}
	// Preparation reuses its sealed workspace, but publication must reopen
	// the imported store. Its underlying open error contains this local path.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(private, "store", "activity.sqlite")
	if err := os.Remove(storePath); err != nil {
		t.Fatal(err)
	}
	if code, out, diag := run(args); code != 1 || !strings.Contains(out, `"state":"partial"`) ||
		!strings.Contains(diag, "Exact evidence or task mapping incomplete") || strings.Contains(diag, storePath) {
		t.Fatalf("publication-preflight diagnostics: code=%d out=%q diag=%q", code, out, diag)
	}
	if calls, err := os.ReadFile(filepath.Join(private, "calls")); err != nil || string(calls) != "x" {
		t.Fatal("publication-preflight failure invoked provider")
	}
}
