package attributioncorpus

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildSyntheticCorpus(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.jsonl")
	record := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Please fix ` + "`valid_name`" + ` in this issue."}]}}` + "\n" + `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Later request included"}]}}` + "\n"
	if e := os.WriteFile(source, []byte(record), 0600); e != nil {
		t.Fatal(e)
	}
	h := sha256.Sum256([]byte(record))
	fp := hex.EncodeToString(h[:])
	idkey := []byte("idkey")
	alias := []byte("aliaskey")
	sid := "Csynthetic"
	eid := IdentityEvent(idkey, "codex", sid, "line:1")
	idx := filepath.Join(dir, "index.sqlite")
	db, e := sql.Open("sqlite", idx)
	if e != nil {
		t.Fatal(e)
	}
	for _, q := range []string{"create table sources(source_id text,agent text,lineage_id text,repository text,branch text,source_fingerprint text)", "create table segments(segment_id text,source_id text,utc text,inherited_copy integer,request text)"} {
		if _, e = db.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = db.Exec("insert into sources values(?,?,?,?,?,?)", sid, "codex", nil, "repo", "branch", fp); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("insert into segments values(?,?,?,?,?)", eid, sid, "2026-11-30T00:00:00Z", 0, "indexed snippet"); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("insert into segments values(?,?,?,?,?)", IdentityEvent(idkey, "codex", sid, "line:2"), sid, "2026-12-02T10:00:00Z", 0, "later snippet"); e != nil {
		t.Fatal(e)
	}
	db.Close()
	inventory := filepath.Join(dir, "map.json")
	raw, _ := json.Marshal(map[string]any{sid: map[string]any{"agent": "codex", "source_path": source}})
	os.WriteFile(inventory, raw, 0600)
	identity := filepath.Join(dir, "id.key")
	os.WriteFile(identity, idkey, 0600)
	key := filepath.Join(dir, "alias.key")
	os.WriteFile(key, alias, 0600)
	hermes := filepath.Join(dir, "hermes.sqlite")
	db, e = sql.Open("sqlite", hermes)
	if e != nil {
		t.Fatal(e)
	}
	db.Exec("create table sessions(id text,started_at real)")
	db.Exec("create table messages(id integer,session_id text,timestamp real,content text,role text,display_kind text,_compressed_summary integer)")
	db.Close()
	c := Config{CutoffUTC: "2026-12-02T00:00:00Z", SourceIndex: idx, Inventory: inventory, HermesState: hermes, IdentityKey: identity, AliasKey: key, Output: filepath.Join(dir, "out.sqlite")}
	result, e := Build(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	if result.Counts["included"] != 1 {
		t.Fatalf("included count %d", result.Counts["included"])
	}
	c.Output = filepath.Join(dir, "later.sqlite")
	c.CutoffUTC = "2026-12-03T00:00:00Z"
	later, e := Build(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	if later.Counts["included"] != 2 {
		t.Fatalf("unexpected corpus inclusion %#v", later.Counts)
	}
	c.Output = filepath.Join(dir, "out.sqlite")
	db, e = sql.Open("sqlite", "file:"+c.Output+"?mode=ro&immutable=1")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var got, parts string
	if e = db.QueryRow("select event_alias,chunks_json from segments").Scan(&got, &parts); e != nil {
		t.Fatal(e)
	}
	if got != DigestAlias(alias, "E", eid) {
		t.Fatal("incorrect event alias")
	}
	var chunks []string
	if e = json.Unmarshal([]byte(parts), &chunks); e != nil {
		t.Fatal(e)
	}
	if len(chunks) != 1 || chunks[0] != "Please fix valid_name in this issue." {
		t.Fatal("incorrect sanitized chunks")
	}
	if _, e = Build(context.Background(), c); e == nil {
		t.Fatal("builder overwrote existing corpus")
	}
	raw, _ = json.Marshal(map[string]any{sid: map[string]any{"agent": "codex", "source_path": source}, "Hmissing": map[string]any{"agent": "hermes"}})
	if e = os.WriteFile(inventory, raw, 0600); e != nil {
		t.Fatal(e)
	}
	c.HermesState = ""
	c.Output = filepath.Join(dir, "missing-hermes.sqlite")
	if _, e = Build(context.Background(), c); e == nil {
		t.Fatal("Hermes inventory without a native session ID bypassed the required state")
	}
}
