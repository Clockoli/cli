package ai

import (
	"bytes"
	"crypto/md5"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSelectiveReplayRequiresExactCursor(t *testing.T) {
	home, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	k := filepath.Join(home, ".kimi")
	root := filepath.Join(k, "sessions", fmt.Sprintf("%x", md5.Sum([]byte(home))), "s")
	if os.MkdirAll(root, 0700) != nil {
		t.Fatal("directory")
	}
	path := filepath.Join(root, "wire.jsonl")
	setup := func(p, s string) {
		t.Helper()
		if e := os.WriteFile(p, []byte(s), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if e = os.MkdirAll(filepath.Join(home, ".git"), 0700); e != nil {
		t.Fatal(e)
	}
	setup(filepath.Join(home, ".git", "config"), "[remote \"origin\"]\n url = git@github.com:example/delta.git\n")
	b, _ := json.Marshal(home)
	setup(filepath.Join(k, "kimi.json"), fmt.Sprintf(`{"work_dirs":[{"path":%s}]}`, b))
	body := `{"type":"metadata","protocol_version":"1.10"}
{"timestamp":1776162400,"message":{"type":"Turn\u0042egin","payload":{"user_input":"Check updates"}}}
{"timestamp":1776162401,"message":{"type":"ContentPart","payload":{"text":"output"}}}
{"timestamp":1776162402,"message":{"type":"StatusUpdate","payload":{"message_id":"test","token_usage":{"input_other":3,"output":2}}}}
{"timestamp":1776162403,"message":{"type":"TurnEnd"}}
`
	setup(path, body)
	list, e := DiscoverGeneric(GenericGrant{Root: k, Project: home, Provider: "kimi"})
	if e != nil || len(list) != 1 {
		t.Fatal("profile")
	}
	orig, e := list[0].Read(t.Context(), ClockoliJSONLCursor{})
	if e != nil {
		t.Fatal(e)
	}
	replay, e := list[0].ReplayVerified(t.Context(), orig.Cursor)
	if e != nil || orig.Records != 5 || replay.Records != 4 || len(orig.Events) != 3 || !reflect.DeepEqual(orig.Events, replay.Events) {
		t.Fatal("wire replay")
	}
	modified := bytes.Replace([]byte(body), []byte("output"), []byte("OUTPUT"), 1)
	setup(path, string(modified))
	if r, e := list[0].ReplayVerified(t.Context(), orig.Cursor); e == nil || len(r.Events) != 0 {
		t.Fatal("changed unselected bytes accepted")
	}
}
func TestCrushAfterWriterCloses(t *testing.T) {
	home, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(home, "crush.db")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec(`PRAGMA journal_mode=WAL;
 CREATE TABLE sessions(id text primary key,parent_session_id text,channel text);
 CREATE TABLE messages(id text primary key,session_id text,role text,created_at integer,model text,parts text,is_summary_message integer);
 INSERT INTO sessions VALUES('root',NULL,NULL);
 INSERT INTO messages VALUES('u','root','user',1776162401,NULL,'[{"type":"text","data":{"text":"Test retry","context":"context"}}]',0);`)
	if db.Close() != nil || e != nil {
		t.Fatal("fixture")
	}
	g := GenericSource{path: path, provider: "crush", format: "sqlite"}
	r, e := g.Read(t.Context(), ClockoliJSONLCursor{})
	if e != nil || len(r.Events) != 2 || r.Events[1].Capabilities().Human {
		st, err := os.Stat(path + "-wal")
		if err == nil {
			t.Log("wal", st.Size())
		}
		t.Fatal("cold read", e, len(r.Events))
	}
}
