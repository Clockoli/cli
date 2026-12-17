package attributionsource

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeDelegatedUserLinesExcludedButDirectMultiTextPreserved(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "claude.jsonl")
	lines := []string{
		`{"type":"user","timestamp":"2026-11-30T10:00:00Z","sessionId":"native","isSidechain":true,"agentId":"worker-1","message":{"role":"user","content":"Delegated secret request"}}`,
		`{"type":"user","timestamp":"2026-11-30T10:01:00Z","sessionId":"native","agentId":"worker-2","message":{"role":"user","content":"Worker request"}}`,
		`{"type":"user","timestamp":"2026-11-30T10:02:00Z","sessionId":"native","isSidechain":true,"message":{"role":"user","content":"Sidechain request"}}`,
		`{"type":"user","timestamp":"2026-11-30T10:03:00Z","sessionId":"native","message":{"role":"user","content":[{"type":"text","text":"<system-reminder>not a prompt</system-reminder>"},{"type":"text","text":"Fix alpha"},{"type":"tool_result","content":"NOT IN PROMPT"},{"type":"image"},{"type":"text","text":"Fix beta"}]}}`,
	}
	if err := os.WriteFile(source, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("test-key"), 0600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state.sqlite")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer);`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	m, _ := json.Marshal(map[string]Entry{"Sclaude": {Agent: "claude", SourcePath: source, NativeSessionID: "native"}})
	inventory := filepath.Join(dir, "map.json")
	if err := os.WriteFile(inventory, m, 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "source.sqlite")
	_, err = Build(context.Background(), Config{CutoffUTC: "2026-12-02T00:00:00Z", SourceMap: inventory, IdentityKey: key, HermesState: state, Output: output, TitlesOutput: filepath.Join(dir, "titles.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", output)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("select request from segments order by utc")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var requests []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || requests[0] != "Fix alpha Fix beta" {
		t.Fatalf("wrong ordered message: %#v", requests)
	}
	var n int
	if err := db.QueryRow("select count(*) from fulltext where segment_id<>''").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("expected exactly one FTS row for the event, got %d", n)
	}
}
