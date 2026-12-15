package attributioncorpus

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildIncludesIndexedClaudeUserWithoutFabricatingToolResult(t *testing.T) {
	root := t.TempDir()
	lines := `{"type":"user","timestamp":"2026-11-30T10:00:00Z","sessionId":"native-claude","message":{"role":"user","content":[{"type":"text","text":123},{"type":"text","text":" "},{"type":"text","text":"Please fix synthetic issue"},{"type":"text","text":"<system-reminder>private</system-reminder>and rerun tests"}]}}` + "\n" +
		"{\"type\":\"user\",\"timestamp\":\"2026-11-30T10:01:00Z\",\"sessionId\":\"native-claude\",\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"tool_result\",\"content\":\"not user context\"}]}}\n"
	source := filepath.Join(root, "claude.jsonl")
	if err := os.WriteFile(source, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(lines))
	idKey, aliasKey := []byte("identity-test"), []byte("alias-test")
	sid := "Sclaude"
	event := IdentityEvent(idKey, "claude", sid, "line:1")
	index := filepath.Join(root, "source.sqlite")
	db, err := sql.Open("sqlite", index)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"create table sources(source_id text,agent text,lineage_id text,repository text,branch text,source_fingerprint text)",
		"create table segments(segment_id text,source_id text,utc text,inherited_copy integer,request text)",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("insert into sources values(?,?,?,?,?,?)", sid, "claude", nil, "", "", hex.EncodeToString(hash[:])); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("insert into segments values(?,?,?,?,?)", event, sid, "2026-11-30T10:00:00Z", 0, "Please fix synthetic issue and rerun tests"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	inventory := filepath.Join(root, "inventory.json")
	data, _ := json.Marshal(map[string]inventoryRow{sid: {Agent: "claude", SourcePath: source, NativeSessionID: "native-claude"}})
	if err := os.WriteFile(inventory, data, 0600); err != nil {
		t.Fatal(err)
	}
	identity, alias := filepath.Join(root, "identity.key"), filepath.Join(root, "alias.key")
	if err := os.WriteFile(identity, idKey, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alias, aliasKey, 0600); err != nil {
		t.Fatal(err)
	}
	hermes := filepath.Join(root, "hermes.sqlite")
	db, err = sql.Open("sqlite", hermes)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"create table sessions(id text,started_at real)",
		"create table messages(id integer,session_id text,timestamp real,content text,role text,display_kind text,_compressed_summary integer)",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(root, "corpus.sqlite")
	result, err := BuildSealed(context.Background(), Config{SourceIndex: index, Inventory: inventory, HermesState: hermes,
		IdentityKey: identity, AliasKey: alias, Output: output, CutoffUTC: "2026-12-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Counts["included"] != 1 {
		t.Fatalf("indexed Claude user excluded: %#v", result.Counts)
	}
	db, err = sql.Open("sqlite", "file:"+filepath.ToSlash(output)+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got, agent, parts string
	if err := db.QueryRow("select event_alias,agent,chunks_json from segments").Scan(&got, &agent, &parts); err != nil {
		t.Fatal(err)
	}
	if got != DigestAlias(aliasKey, "E", event) || agent != "claude" {
		t.Fatal("incorrect native Claude alias")
	}
	var chunks []string
	if err := json.Unmarshal([]byte(parts), &chunks); err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 || chunks[0] != "Please fix synthetic issue" || chunks[1] != "and rerun tests" {
		t.Fatalf("unexpected synthetic chunks: %#v", chunks)
	}
}
