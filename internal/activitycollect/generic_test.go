package activitycollect

import (
	"crypto/md5"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	store "github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func genericFile(t *testing.T, p, data string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(data), 0600); e != nil {
		t.Fatal(e)
	}
}
func TestNativeGenericRestart(t *testing.T) {
	ctx := t.Context()
	home, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	proj := filepath.Join(home, "p")
	genericFile(t, filepath.Join(proj, ".git", "config"), "[remote \"origin\"]\n url = git@github.com:example/work.git\n")
	wd, _ := json.Marshal(proj)
	k := filepath.Join(home, "kimi")
	h := fmt.Sprintf("%x", md5.Sum([]byte(proj)))
	genericFile(t, filepath.Join(k, "kimi.json"), fmt.Sprintf(`{"work_dirs":[{"path":%s}]}`, wd))
	genericFile(t, filepath.Join(k, "user-history", h+".jsonl"), "{\"content\":\"review\"}\n")
	path := filepath.Join(k, "sessions", h, "s", "wire.jsonl")
	begin := `{"timestamp":1776162400,"message":{"type":"TurnBegin","payload":{"user_input":"review"}}}` + "\n"
	end := `{"timestamp":1776162402,"message":{"type":"StatusUpdate","payload":{"message_id":"step","token_usage":{"input_other":50,"input_cache_read":3,"output":6}}}}
{"timestamp":1776162405,"message":{"type":"TurnEnd","payload":{}}}
`
	genericFile(t, path, begin)
	kilo := filepath.Join(home, "kilo")
	genericFile(t, filepath.Join(kilo, "globalState.json"), fmt.Sprintf(`{"taskHistory":[{"id":"x","workspace":%s}]}`, wd))
	ui := filepath.Join(kilo, "tasks", "x", "ui_messages.json")
	head := `[{"ts":1776162400000,"type":"ask","ask":"resume_task"},{"ts":1776162401000,"type":"say","say":"user_feedback","text":"continue"}`
	api := `,{"ts":1776162402000,"type":"say","say":"api_req_started","text":"{\"tokensIn\":10,\"tokensOut\":4,\"cacheReads\":3}"}`
	genericFile(t, ui, head+"]")
	crush := filepath.Join(proj, ".crush")
	if e = os.Mkdir(crush, 0700); e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", filepath.Join(crush, "crush.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	exec := func(q string) {
		if _, e := db.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	exec(`PRAGMA journal_mode=WAL;PRAGMA wal_autocheckpoint=0;
 CREATE TABLE sessions(id text primary key,parent_session_id text,channel text);
 CREATE TABLE messages(id text primary key,session_id text,role text,created_at integer,model text,parts text,is_summary_message integer);
 INSERT INTO sessions VALUES('s',NULL,NULL),('c','s',NULL);
 INSERT INTO messages VALUES('u','c','user',1776162400,NULL,'[{"type":"text","data":{"text":"query"}}]',0);`)
	grants := []ai.GenericGrant{{Provider: "kimi", Project: proj, Root: k}, {Provider: "kilocode", Project: proj, Root: kilo}, {Provider: "crush", Project: proj, Root: crush}}
	run := func(fail bool, usage int64) (GenericStats, []GenericRequest) {
		t.Helper()
		s, e := store.Open(ctx, store.Options{ConfigDir: filepath.Join(home, "ledger")})
		if e != nil {
			t.Fatal(e)
		}
		defer s.Close()
		stats, rows, e := CollectGeneric(ctx, s, grants, true)
		if (e != nil) != fail {
			t.Fatal("collection", stats, e)
		}
		sum, e := s.Summary(ctx)
		if e != nil || sum.UsageEvents != usage {
			t.Fatalf("usage=%d expected=%d err=%v", sum.UsageEvents, usage, e)
		}
		return stats, rows
	}
	a, r := run(false, 0)
	if len(r) != 1 || a.Origins["child"] != 2 {
		t.Fatal("origins", a, len(r))
	}
	if a, _ = run(false, 0); a.Unchanged != 3 {
		t.Fatal(a)
	}
	exec("BEGIN IMMEDIATE;UPDATE sessions SET parent_session_id=NULL WHERE id='c'")
	if _, r := run(false, 0); len(r) != 1 {
		t.Fatal("uncommitted WAL rows escaped")
	}
	exec("ROLLBACK")
	genericFile(t, path, `{"type":"metadata","protocol_version":"9.9"}`+"\n"+begin)
	run(true, 0)
	genericFile(t, path, begin+`{"type":"metadata","protocol_version":"1.10"}`+"\n")
	run(true, 0)
	genericFile(t, path, begin+"{")
	run(true, 0)
	genericFile(t, path, begin+end)
	genericFile(t, ui, head+api+"]")
	exec("UPDATE sessions SET parent_session_id=NULL WHERE id='c'")
	a, r2 := run(false, 2)
	if a.Appends != 1 || a.Replacements != 2 || a.Origins["probable"] != 1 || len(r2) != 2 || r2[1].ID != r[0].ID || r2[0].End.Sub(r2[0].Start).Milliseconds() != 5000 {
		t.Fatal("reconciliation", a, len(r2))
	}
	run(false, 2)
	exec("DELETE FROM messages")
	genericFile(t, ui, head+"]")
	run(false, 1)
	genericFile(t, path, begin)
	run(false, 0)
	if e = os.Rename(path, path+".old"); e != nil {
		t.Fatal(e)
	}
	genericFile(t, path, begin+end)
	a, _ = run(false, 1)
	if a.Replacements != 1 {
		t.Fatal(a)
	}
	genericFile(t, path, begin+end+end)
	run(false, 1)
	if e = os.Remove(path); e != nil {
		t.Fatal(e)
	}
	_, r2 = run(false, 1)
	if len(r2) != 1 {
		t.Fatal("deleted request still present")
	}
}
