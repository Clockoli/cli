package attributionsource

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestBuildSynthetic(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	os.WriteFile(key, []byte("test-key"), 0600)
	jsonl := filepath.Join(dir, "source.jsonl")
	os.WriteFile(jsonl, []byte(strings.Join([]string{
		`{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"git":{"repository_url":"https://github.com/Team/Repo.git","branch":"feature/a"}}}`,
		`{"timestamp":"2026-12-01T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix https://github.com/Team/Repo/issues/42 and password=unprintable"}]}}`,
		`{"timestamp":"2026-12-02T00:00:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"after cutoff"}]}}`,
	}, "\n")+"\n"), 0600)
	state := filepath.Join(dir, "state.sqlite")
	db, e := sql.Open("sqlite", state)
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec(`CREATE TABLE sessions(id TEXT,started_at REAL,ended_at REAL,title TEXT,cwd TEXT,git_repo_root TEXT,git_branch TEXT,parent_session_id TEXT); CREATE TABLE messages(id INTEGER,session_id TEXT,timestamp REAL,content TEXT,message_uid TEXT,role TEXT,display_kind TEXT,_compressed_summary INTEGER);
 INSERT INTO sessions VALUES('parent',1796100000,NULL,'Parent',NULL,NULL,NULL,NULL),('child',1796100001,NULL,'Child',NULL,NULL,NULL,'parent'),('later',1796173200,NULL,'Later',NULL,NULL,NULL,NULL);
 INSERT INTO messages VALUES(1,'parent',1796100002,'Do something','uid','user',NULL,0),(2,'child',1796100003,'Do something','uid','user',NULL,0),(3,'child',1796169600,'after cutoff','uid2','user',NULL,0),(4,'later',1796173201,'new session request','uid3','user',NULL,0);`)
	if e != nil {
		t.Fatal(e)
	}
	db.Close()
	entries := map[string]Entry{"C1": {Agent: "codex", SourcePath: jsonl}, "H1": {Agent: "hermes", NativeSessionID: "parent"}, "H2": {Agent: "hermes", NativeSessionID: "child"}, "H3": {Agent: "hermes", NativeSessionID: "later"}}
	m, _ := json.Marshal(entries)
	sourceMap := filepath.Join(dir, "map.json")
	os.WriteFile(sourceMap, m, 0600)
	out := filepath.Join(dir, "index.sqlite")
	title := filepath.Join(dir, "titles.sqlite")
	res, e := Build(context.Background(), Config{CutoffUTC: "2026-12-02T00:00:00Z", SourceMap: sourceMap, IdentityKey: key, HermesState: state, Output: out, TitlesOutput: title})
	if e != nil {
		t.Fatal(e)
	}
	if res.Counts["sources_hermes"] != 2 || res.Counts["requests_hermes"] != 2 || res.Counts["inherited_hermes"] != 1 || res.Counts["requests_codex"] != 1 {
		t.Fatalf("counts %#v", res.Counts)
	}
	later := Config{SourceMap: sourceMap, IdentityKey: key, HermesState: state, Output: filepath.Join(dir, "later.sqlite"), TitlesOutput: filepath.Join(dir, "later-titles.sqlite"), CutoffUTC: "2026-12-03T00:00:00Z"}
	laterResult, e := Build(context.Background(), later)
	if e != nil {
		t.Fatal(e)
	}
	if laterResult.Counts["requests_codex"] != 2 || laterResult.Counts["requests_hermes"] != 4 || laterResult.Counts["sources_hermes"] != 3 {
		t.Fatalf("later cutoff omitted activity: %#v", laterResult.Counts)
	}
	full, e := sql.Open("sqlite", out)
	if e != nil {
		t.Fatal(e)
	}
	defer full.Close()
	var repo, branch string
	if e = full.QueryRow(`select repository,branch from sources where source_id='C1'`).Scan(&repo, &branch); e != nil || repo != "team/repo" || branch != "feature/a" {
		t.Fatalf("repo %q branch %q err %v", repo, branch, e)
	}
	var request, refs string
	if e = full.QueryRow(`select request,issue_refs from segments where source_id='C1'`).Scan(&request, &refs); e != nil || strings.Contains(request, "unprintable") || refs != `["https://github.com/Team/Repo/issues/42"]` {
		t.Fatalf("request %q refs %q err %v", request, refs, e)
	}
	var n int
	full.QueryRow(`select count(*) from fulltext where fulltext match 'Fix'`).Scan(&n)
	if n != 1 {
		t.Fatalf("fts %d", n)
	}
	titles, e := sql.Open("sqlite", title)
	if e != nil {
		t.Fatal(e)
	}
	defer titles.Close()
	titles.QueryRow(`select count(*) from segments`).Scan(&n)
	if n != 0 {
		t.Fatalf("title segments %d", n)
	}
	if _, e = Build(context.Background(), Config{CutoffUTC: "2026-12-02T00:00:00Z", SourceMap: sourceMap, IdentityKey: key, HermesState: state, Output: out, TitlesOutput: title}); e == nil {
		t.Fatal("overwrote index")
	}
}
