package attributionnative

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildSyntheticLineageAndSourceGates(t *testing.T) {
	dir := t.TempDir()
	mkdb := func(name, ddl string) *sql.DB {
		t.Helper()
		db, e := sql.Open("sqlite", filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec(ddl); e != nil {
			t.Fatal(e)
		}
		return db
	}
	corpus := mkdb("corpus.sqlite", "create table segments(event_alias text,source_id text,logical_alias text,utc text,agent text,repository text,branch text,chunks_json text,typed_refs_json text,partial integer)")
	index := mkdb("index.sqlite", "create table sources(source_id text,agent text,title text,source_fingerprint text)")
	state := mkdb("state.sqlite", "create table sessions(id text,created_source text,started_at integer)")
	idKey, aliasKey := []byte("id-key"), []byte("alias-key")
	idPath, aliasPath := filepath.Join(dir, "identity.key"), filepath.Join(dir, "alias.key")
	for p, v := range map[string][]byte{idPath: idKey, aliasPath: aliasKey} {
		if e := os.WriteFile(p, v, 0600); e != nil {
			t.Fatal(e)
		}
	}
	codexPath := filepath.Join(dir, "codex.jsonl")
	lines := `{"timestamp":"2026-11-01T00:00:00Z","type":"session_meta","payload":{"id":"native"}}
{"timestamp":"2026-11-01T00:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}
{"timestamp":"2026-11-01T00:00:02Z","type":"response_item","payload":{"type":"message","role":"user"}}
{"timestamp":"2026-11-01T00:00:03Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn"}}
{"timestamp":"2026-12-02T10:00:00Z","type":"event_msg","payload":{"type":"task_started","turn_id":"later"}}
{"timestamp":"2026-12-02T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user"}}
{"timestamp":"2026-12-02T10:00:02Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"later"}}
`
	if e := os.WriteFile(codexPath, []byte(lines), 0600); e != nil {
		t.Fatal(e)
	}
	fingerprint, e := fileHash(codexPath)
	if e != nil {
		t.Fatal(e)
	}
	claudePath := filepath.Join(dir, "claude.jsonl")
	if e := os.WriteFile(claudePath, []byte("synthetic Claude source\n"), 0600); e != nil {
		t.Fatal(e)
	}
	claudeHash, e := fileHash(claudePath)
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range []struct{ sid, agent, title, fp string }{{"codex", "codex", "Synthetic title", fingerprint}, {"hermes", "hermes", "Hermes", "h"}, {"sub", "hermes", "Sub", "s"}, {"claude", "claude", "Claude", claudeHash}} {
		if _, e = index.Exec("insert into sources values(?,?,?,?)", v.sid, v.agent, v.title, v.fp); e != nil {
			t.Fatal(e)
		}
	}
	for _, v := range []struct{ id, kind string }{{"native-hermes", "tui"}, {"native-sub", "subagent"}} {
		if _, e = state.Exec("insert into sessions values(?,?,?)", v.id, v.kind, 1); e != nil {
			t.Fatal(e)
		}
	}
	event := "C" + keyed(idKey, "event", "codex", "codex", "line:3")
	alias := corpusAlias(aliasKey, event)
	for _, v := range []struct{ event, sid, agent, logical, stamp string }{{alias, "codex", "codex", "old", "2026-11-01T00:00:02.000Z"}, {"Ehermes1", "hermes", "hermes", "line", "2026-11-01T00:00:04.000Z"}, {"Ehermes2", "hermes", "hermes", "line", "2026-11-01T00:00:05.000Z"}, {"Esub", "sub", "hermes", "other", "2026-11-01T00:00:06.000Z"}} {
		if _, e = corpus.Exec("insert into segments values(?,?,?,?,?,?,?,?,?,?)", v.event, v.sid, v.logical, v.stamp, v.agent, "repo", "branch", `["synthetic"]`, `[]`, 0); e != nil {
			t.Fatal(e)
		}
	}
	lateEvent := "C" + keyed(idKey, "event", "codex", "codex", "line:6")
	if _, e = corpus.Exec("insert into segments values(?,?,?,?,?,?,?,?,?,?)", "Eclaude", "claude", "claude", "2026-11-01T00:00:07.000Z", "claude", "repo", "branch", `["Claude request"]`, `[]`, 0); e != nil {
		t.Fatal(e)
	}
	lateAlias := corpusAlias(aliasKey, lateEvent)
	if _, e = corpus.Exec("insert into segments values(?,?,?,?,?,?,?,?,?,?)", lateAlias, "codex", "old", "2026-12-02T10:00:01.000Z", "codex", "repo", "branch", `["later"]`, `[]`, 0); e != nil {
		t.Fatal(e)
	}
	inv := map[string]inventoryEntry{"codex": {Agent: "codex", SourcePath: codexPath}, "hermes": {Agent: "hermes", NativeSessionID: "native-hermes"}, "sub": {Agent: "hermes", NativeSessionID: "native-sub"}, "claude": {Agent: "claude", NativeSessionID: "native-claude", SourcePath: claudePath}}
	encoded, _ := json.Marshal(inv)
	invPath := filepath.Join(dir, "inventory.json")
	if e = os.WriteFile(invPath, encoded, 0600); e != nil {
		t.Fatal(e)
	}
	corpus.Close()
	index.Close()
	state.Close()
	cfg := Config{CutoffUTC: "2026-12-02T00:00:00Z", Corpus: filepath.Join(dir, "corpus.sqlite"), SourceIndex: filepath.Join(dir, "index.sqlite"), Inventory: invPath, HermesState: filepath.Join(dir, "state.sqlite"), IdentityKey: idPath, AliasKey: aliasPath, Output: filepath.Join(dir, "output.sqlite")}
	got, e := Build(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	if got.ActivityCount != 4 || got.Counts["activities_claude"] != 1 || got.Counts["hermes_subagent_excluded"] != 1 || got.Counts["native_status_completed"] != 1 {
		t.Fatalf("unexpected counts: %v", got.Counts)
	}
	db, e := readOnly(cfg.Output, true)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var claudeStatus string
	if e = db.QueryRow("select native_status from activities where event_alias='Eclaude'").Scan(&claudeStatus); e != nil || claudeStatus != "no_reliable_native_turn" {
		t.Fatalf("Claude native turn must remain unknown: %q %v", claudeStatus, e)
	}
	var status, start, end, turn, logical string
	if e = db.QueryRow("select native_status,native_start,native_end,native_turn_alias,logical_alias from activities where event_alias=?", alias).Scan(&status, &start, &end, &turn, &logical); e != nil {
		t.Fatal(e)
	}
	if status != "completed" || start != "2026-11-01T00:00:01.000Z" || end != "2026-11-01T00:00:03.000Z" || turn == "" || logical == "old" {
		t.Fatal("native turn not preserved")
	}
	var prior string
	if e = db.QueryRow("select prior_events_json from activities where event_alias='Ehermes2'").Scan(&prior); e != nil {
		t.Fatal(e)
	}
	if prior != `["A`+keyed(aliasKey, "activity", "Ehermes1")+`"]` {
		t.Fatal("preceding context differs")
	}
	frozen, _, _, e := codexBoundaries(codexPath, "codex", idKey, aliasKey)
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := frozen[lateAlias]; ok {
		t.Fatal("frozen native boundary included later event")
	}
	bound, e := effectiveCutoff("2026-12-03T00:00:00Z")
	if e != nil {
		t.Fatal(e)
	}
	live, _, _, e := codexBoundariesBefore(codexPath, "codex", idKey, aliasKey, bound)
	if e != nil {
		t.Fatal(e)
	}
	if live[lateAlias].Status != "completed" {
		t.Fatalf("later native event absent: %#v", live[lateAlias])
	}
	cfg.Output = filepath.Join(dir, "later.sqlite")
	cfg.CutoffUTC = "2026-12-03T00:00:00Z"
	later, e := Build(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	if later.ActivityCount != 5 {
		t.Fatalf("later activity missing: %+v", later)
	}
	claudeOnly, e := sql.Open("sqlite", filepath.Join(dir, "corpus.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = claudeOnly.Exec("delete from segments where agent != 'claude'"); e != nil {
		t.Fatal(e)
	}
	if e = claudeOnly.Close(); e != nil {
		t.Fatal(e)
	}
	cfg.Output = filepath.Join(dir, "claude-only.sqlite")
	only, e := Build(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	if only.ActivityCount != 1 || only.Counts["activities_claude"] != 1 {
		t.Fatalf("Claude-only count: %+v", only)
	}
	cfg.Output = filepath.Join(dir, "output.sqlite")
	if _, e = Build(context.Background(), cfg); e == nil {
		t.Fatal("create-once output overwritten")
	}
	inv["hermes"] = inventoryEntry{Agent: "hermes"}
	inv["sub"] = inventoryEntry{Agent: "hermes"}
	encoded, _ = json.Marshal(inv)
	if e = os.WriteFile(invPath, encoded, 0600); e != nil {
		t.Fatal(e)
	}
	cfg.HermesState = ""
	cfg.Output = filepath.Join(dir, "missing-hermes.sqlite")
	if _, e = Build(context.Background(), cfg); e == nil {
		t.Fatal("Hermes inventory without native session IDs bypassed the required state")
	}
}
