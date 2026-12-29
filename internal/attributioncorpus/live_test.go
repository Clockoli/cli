package attributioncorpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLiveHermesWALBoundedSelectedMessages(t *testing.T) {
	dir := t.TempDir()
	put := func(name string, b []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	idKey, aliasKey := []byte("identity"), []byte("alias")
	idx := filepath.Join(dir, "index.sqlite")
	db, err := sql.Open("sqlite", idx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"create table sources(source_id text,agent text,lineage_id text,repository text,branch text,source_fingerprint text)", "create table segments(segment_id text,source_id text,utc text,inherited_copy integer,request text)"} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec("insert into sources values('H','hermes','H',null,null,'')"); err != nil {
		t.Fatal(err)
	}
	eid := IdentityEvent(idKey, "hermes", "H", "row:1")
	if _, err = db.Exec("insert into segments values(?,?,?,?,?)", eid, "H", "2026-12-05T00:00:00.000Z", 0, "recent request"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	state := filepath.Join(dir, "state.sqlite")
	writer, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err = writer.Exec("pragma journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"create table sessions(id text primary key,started_at real,created_source text)", "create table messages(id integer primary key,session_id text,timestamp real,content text,role text,display_kind text,_compressed_summary integer)", "create index idx_messages_session on messages(session_id,timestamp)"} {
		if _, err = writer.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// Keep the writer open: the new rows remain visible through WAL, not immutable main-db reads.
	for _, q := range []string{"insert into sessions values('old',1760000000,'tui')", "insert into sessions values('other',1760000000,'tui')", "insert into messages values(1,'old',1796428800,'recent request','user',null,0)", "insert into messages values(2,'other',1796428800,'unrelated request','user',null,0)", "insert into messages values(3,'old',1764000000,'outside window','user',null,0)"} {
		if _, err = writer.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	inventory, _ := json.Marshal(map[string]any{"H": map[string]string{"agent": "hermes", "native_session_id": "old"}})
	cfg := Config{SourceIndex: idx, Inventory: put("inventory.json", inventory), HermesState: state, IdentityKey: put("id.key", idKey), AliasKey: put("alias.key", aliasKey), Output: filepath.Join(dir, "out.sqlite"), HermesLive: true, CohortStartUTC: "2026-12-01T00:00:00Z", CutoffUTC: "2026-12-06T00:00:00Z"}
	result, err := BuildSealed(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if result.Counts["included"] != 1 || result.HermesInputFingerprint == "" {
		t.Fatalf("live WAL row or fingerprint missing: %+v", result)
	}
	if _, err = writer.Exec("update messages set content='edited after indexing' where id=1"); err != nil {
		t.Fatal(err)
	}
	cfg.Output = filepath.Join(dir, "edited.sqlite")
	if _, err = BuildSealed(context.Background(), cfg); err == nil {
		t.Fatal("live native text changed after indexing without rejection")
	}
	if _, err = os.Stat(cfg.Output); !os.IsNotExist(err) {
		t.Fatal("failed output was not removed")
	}
	if _, err = writer.Exec("update messages set content='recent request' where id=1"); err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Exec("drop index idx_messages_session"); err != nil {
		t.Fatal(err)
	}
	cfg.Output = filepath.Join(dir, "no-index.sqlite")
	if _, err = BuildSealed(context.Background(), cfg); err == nil {
		t.Fatal("missing index silently allowed a full messages scan")
	}
	cfg.Output = filepath.Join(dir, "invalid.sqlite")
	cfg.CohortStartUTC = "bad"
	if _, err = BuildSealed(context.Background(), cfg); err == nil {
		t.Fatal("invalid cohort accepted")
	}
}
