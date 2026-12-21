package clockoli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestAttributionRunIncrementalHermesSQLiteAppend(t *testing.T) {
	export := timeExport(t)
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, content string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	state := filepath.Join(root, "state.sqlite")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer); insert into sessions(id,started_at,title,git_repo_root,git_branch) values('hermes-synthetic',1795132800,'Private task title','foo','issue-123'); insert into messages(id,session_id,timestamp,content,message_uid,role) values(1,'hermes-synthetic',1795132802,'Fix private task title in foo canary','uid-one','user')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	selected, _ := json.Marshal(map[string]any{"H1": map[string]any{"agent": "hermes", "native_session_id": "hermes-synthetic"}})
	for _, d := range []string{"cache", "store"} {
		if err := os.Mkdir(filepath.Join(root, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(root, "cache")
	storeDB := filepath.Join(root, "store", "activity.sqlite")
	args := []string{"attribution", "run", "--db", storeDB, "--directory", export, "--source-map", put("map.json", string(selected)), "--identity-key", put("identity.key", "synthetic-identity"), "--alias-key", put("alias.key", "synthetic-alias"), "--hermes-state", state, "--graph", put("graph.json", `{"nodes":[],"edges":[]}`), "--cache-root", cache, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--cohort-start-utc", "2026-08-25T00:00:00.000Z", "--cutoff-utc", "2026-12-02T00:00:00.000Z", "--complete", "--attest-unfiltered"}
	review := append(append([]string{}, args...), "--provider", "codex", "--codex-executable", filepath.Join(t.TempDir(), "never-execute"), "--codex-model", "synthetic-model", "--ack-codex-read-only-risk")
	var out, diag bytes.Buffer
	run := func(argv []string, want int) {
		t.Helper()
		out.Reset()
		diag.Reset()
		if code := Run(argv, &out, &diag); code != want {
			t.Fatalf("run code=%d want=%d out=%s diag=%s", code, want, out.String(), diag.String())
		}
	}
	type item struct {
		ID string `json:"case_id"`
	}
	draftCases := func() []item {
		t.Helper()
		paths, err := filepath.Glob(filepath.Join(cache, "*", "port", "batch", "provider-input-draft-v4.json"))
		if err != nil {
			t.Fatal(err)
		}
		var best []item
		for _, path := range paths {
			b, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			var v struct {
				Cases []item `json:"cases"`
			}
			if e := json.Unmarshal(b, &v); e != nil {
				t.Fatal(e)
			}
			if len(v.Cases) > len(best) {
				best = v.Cases
			}
		}
		return best
	}
	response := func(items []item) string {
		results := []map[string]any{}
		for _, item := range items {
			results = append(results, map[string]any{"case_id": item.ID, "selected_task_ids": []string{}, "confidence": "abstain", "reason_code": "insufficient"})
		}
		b, _ := json.Marshal(map[string]any{"results": results})
		return string(b)
	}
	run(review, 1)
	first := draftCases()
	if len(first) != 1 {
		t.Fatalf("first cases=%d", len(first))
	}
	fixture := put("response.json", response(first))
	testArgs := append(append([]string{}, args...), "--provider", "test", "--test-response", fixture)
	run(testArgs, 0)
	priorSize, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}
	priorHash, err := runPreparationHash(state)
	if err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into messages(id,session_id,timestamp,content,message_uid,role) values(2,'hermes-synthetic',1795132804,'Review private task title in foo canary','uid-two','user')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	afterHash, err := runPreparationHash(state)
	if err != nil {
		t.Fatal(err)
	}
	if priorHash == afterHash || incrementalPrefix(state, priorSize.Size(), priorHash) {
		t.Fatal("fixture did not rewrite the SQLite prefix")
	}
	run(review, 1)
	next := draftCases()
	if len(next) != 2 {
		t.Fatalf("appended cases=%d, diag=%s", len(next), diag.String())
	}
	if err := os.WriteFile(fixture, []byte(response(next)), 0600); err != nil {
		t.Fatal(err)
	}
	run(testArgs, 0)
	read, err := sql.Open("sqlite", storeDB)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	var usage int
	if err := read.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-test'`).Scan(&usage); err != nil || usage != 2 {
		t.Fatalf("usage=%d err=%v", usage, err)
	}
	var offers int
	if err := read.QueryRow(`select count(*) from attribution_predictions where invocation_id=(select id from attribution_usage where model_id='synthetic-test' order by rowid desc limit 1)`).Scan(&offers); err != nil || offers != 1 {
		t.Fatalf("new offers=%d err=%v", offers, err)
	}
}
