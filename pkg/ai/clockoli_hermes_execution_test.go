//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHermesWorkerProof(t *testing.T) {
	dir := t.TempDir()
	task := filepath.Join(dir, "cache/delegation/live/synthetic/task-0.log")
	if e := os.MkdirAll(filepath.Dir(task), 0700); e != nil {
		t.Fatal(e)
	}
	text := "=== Hermes subagent live transcript ===\ndelegation: synthetic   task: 0\n02:10:11 final    | status=completed duration=3.25s summary: synthetic\n02:10:12 final    | end status=completed\n"
	if e := os.WriteFile(task, []byte(text), 0600); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "state.db")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`PRAGMA journal_mode=WAL;
    CREATE TABLE sessions(id TEXT PRIMARY KEY,created_source TEXT,source TEXT,started_at REAL,ended_at REAL,last_activity_at REAL,parent_session_id TEXT,end_reason TEXT);
    CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,timestamp REAL,role TEXT,content TEXT,tool_name TEXT,tool_call_id TEXT,display_kind TEXT,_compressed_summary INTEGER);
    CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at));
    CREATE INDEX idx_messages_session ON messages(session_id,timestamp);
    INSERT INTO sessions VALUES('parent','tui','local',101,NULL,150,NULL,NULL),('worker','subagent','subagent',121,127,127,'parent','agent_close');
    INSERT INTO messages(id,session_id,timestamp,role,content) VALUES (1,'parent',111,'user','please investigate'),(2,'worker',121,'user','investigate ticket'),(4,'parent',141,'user','other');
    INSERT INTO messages(id,session_id,timestamp,role,tool_name,tool_call_id,content) VALUES(3,'parent',121,'tool','delegate_task','call',json_object('status','dispatched','mode','background','delegation_id','synthetic','goals',json_array('investigate ticket'),'live_transcripts',json_array(?)))`, task)
	if e != nil {
		t.Fatal(e)
	}
	read := func() []HermesExecution {
		ops, e := ReadHermesExecutions(context.Background(), path, time.Unix(100, 0), time.Unix(200, 0), func(m LocalHermesDateMessage) string {
			if m.ID == 1 {
				return "matched"
			}
			return ""
		})
		if e != nil {
			t.Fatal(e)
		}
		return ops
	}
	if ops := read(); len(ops) != 1 || ops[0].DurationMS == nil || *ops[0].DurationMS != 3250 || ops[0].Child != "worker" {
		t.Fatalf("worker proof: %+v", ops)
	}
	if e := os.WriteFile(task, []byte(text+text), 0600); e != nil {
		t.Fatal(e)
	}
	if ops := read(); len(ops) != 1 || ops[0].DurationMS != nil {
		t.Fatal("ambiguous timing was accepted")
	}
	if _, e = db.Exec("UPDATE messages SET timestamp=120 WHERE id=4"); e != nil {
		t.Fatal(e)
	}
	if len(read()) != 0 {
		t.Fatal("worker crossed into unmatched request")
	}
}
