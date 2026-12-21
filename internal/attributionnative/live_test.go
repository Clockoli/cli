package attributionnative

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLiveHermesWALOriginForOldSelectedSession(t *testing.T) {
	dir := t.TempDir()
	put := func(name string, b []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if e := os.WriteFile(p, b, 0600); e != nil {
			t.Fatal(e)
		}
		return p
	}
	index := filepath.Join(dir, "index.sqlite")
	db, e := sql.Open("sqlite", index)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("create table sources(source_id text,agent text,title text,source_fingerprint text)"); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("insert into sources values('H','hermes','Hermes','')"); e != nil {
		t.Fatal(e)
	}
	db.Close()
	corpus := filepath.Join(dir, "corpus.sqlite")
	db, e = sql.Open("sqlite", corpus)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("create table segments(event_alias text,source_id text,logical_alias text,utc text,agent text,repository text,branch text,chunks_json text,typed_refs_json text,partial integer)"); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("insert into segments values('E','H','L','2026-12-05T00:00:00.000Z','hermes',null,null,'[\"request\"]','[]',0)"); e != nil {
		t.Fatal(e)
	}
	db.Close()
	state := filepath.Join(dir, "state.sqlite")
	writer, e := sql.Open("sqlite", state)
	if e != nil {
		t.Fatal(e)
	}
	defer writer.Close()
	if _, e = writer.Exec("pragma journal_mode=WAL"); e != nil {
		t.Fatal(e)
	}
	if _, e = writer.Exec("create table sessions(id text primary key,created_source text,started_at real)"); e != nil {
		t.Fatal(e)
	}
	if _, e = writer.Exec("insert into sessions values('old','tui',1760000000),('other','subagent',1760000000)"); e != nil {
		t.Fatal(e)
	}
	inv, _ := json.Marshal(map[string]any{"H": map[string]string{"agent": "hermes", "native_session_id": "old"}})
	cfg := Config{Corpus: corpus, SourceIndex: index, Inventory: put("inv.json", inv), HermesState: state, IdentityKey: put("id", []byte("identity")), AliasKey: put("alias", []byte("alias")), Output: filepath.Join(dir, "out.sqlite"), HermesLive: true, CohortStartUTC: "2026-12-01T00:00:00Z", CutoffUTC: "2026-12-06T00:00:00Z"}
	got, e := BuildSealed(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	if got.ActivityCount != 1 || got.Counts["hermes_session_origin_rows"] != 1 || got.HermesInputFingerprint == "" {
		t.Fatalf("unexpected origin/result: %+v", got)
	}
	output, e := sql.Open("sqlite", "file:"+cfg.Output+"?mode=ro&immutable=1")
	if e != nil {
		t.Fatal(e)
	}
	defer output.Close()
	var status string
	var start, end, turn sql.NullString
	if e = output.QueryRow("select native_status,native_start,native_end,native_turn_alias from activities where event_alias='E'").Scan(&status, &start, &end, &turn); e != nil {
		t.Fatal(e)
	}
	if status != "user_message_boundary_only" || start.Valid || end.Valid || turn.Valid {
		t.Fatalf("fabricated Hermes turn: %q %+v %+v %+v", status, start, end, turn)
	}
	cfg.Output = filepath.Join(dir, "bad.sqlite")
	cfg.CohortStartUTC = "invalid"
	if _, e = BuildSealed(context.Background(), cfg); e == nil {
		t.Fatal("invalid cohort accepted")
	}
}
