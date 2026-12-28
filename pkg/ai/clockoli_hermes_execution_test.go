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
func TestInstructionHermesBoundaries(t *testing.T) {
	db, e := sql.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,timestamp REAL,role TEXT,display_kind TEXT,finish_reason TEXT,content TEXT);
 INSERT INTO messages VALUES(1,'s',101,'user',null,null,''),(2,'s',110,'assistant',null,'tool_calls',''),(3,'s',121,'tool',null,null,''),(4,'s',123,'assistant',null,'stop',''),(5,'s',130,'user','async_delegation_complete',null,'[ASYNC DELEGATION BATCH COMPLETE — deleg_abc]'),(6,'s',134,'assistant',null,'stop',''),(7,'s',150,'user',null,null,''),(8,'s',160,'assistant',null,'stop',''); ALTER TABLE messages ADD COLUMN tool_name TEXT;`)
	if e != nil {
		t.Fatal(e)
	}
	tx, _ := db.Begin()
	defer tx.Rollback()
	m := LocalHermesDateMessage{}
	m.Timestamp = time.Unix(101, 0)
	m.ID = 1
	m.SessionID = "s"
	parts, e := hermesParent(context.Background(), tx, m, time.Unix(180, 0), map[string]bool{"deleg_abc": true})
	if e != nil || len(parts) != 2 || parts[0].Start != 101000 || parts[0].End != 123000 || parts[1].Start != 130000 || parts[1].End != 134000 {
		t.Fatal(parts, e)
	}
	parts, e = hermesParent(context.Background(), tx, m, time.Unix(180, 0), nil)
	if e != nil || len(parts) != 1 {
		t.Fatal("unrelated notification", parts, e)
	}
	parts, e = hermesParent(context.Background(), tx, m, time.Unix(122, 0), nil)
	if e != nil || len(parts) != 1 || parts[0].End != 121000 || !parts[0].Partial {
		t.Fatal("missing cutoff prefix", parts, e)
	}
	if parts[0].Model != "" {
		t.Fatal("older native schema claimed a model", parts)
	}
	if _, err := tx.Exec(`CREATE TABLE sessions(id TEXT,model TEXT);
 CREATE TABLE session_model_usage(session_id TEXT,model TEXT,task TEXT,api_call_count INTEGER);
 INSERT INTO sessions VALUES('s','gpt-5');
 INSERT INTO session_model_usage VALUES('s','gpt-5','',2),('s','gpt-4','compression',1),('child','gpt-4','',2);`); err != nil {
		t.Fatal(err)
	}
	parts, e = hermesParent(context.Background(), tx, m, time.Unix(180, 0), map[string]bool{"deleg_abc": true})
	if e != nil || len(parts) != 2 || parts[0].Model != "gpt-5" || parts[1].Model != "gpt-5" {
		t.Fatal("native main model should label intervals independently of auxiliary calls", parts, e)
	}
	if _, err := tx.Exec("INSERT INTO session_model_usage VALUES('s','gpt-4','',1)"); err != nil {
		t.Fatal(err)
	}
	parts, e = hermesParent(context.Background(), tx, m, time.Unix(180, 0), nil)
	if e != nil || len(parts) != 1 || parts[0].Model != "" {
		t.Fatal("multiple main models cannot label an interval", parts, e)
	}
	if _, err := tx.Exec("UPDATE messages SET display_kind='hidden',finish_reason=NULL WHERE id=4"); err != nil {
		t.Fatal(err)
	}
	parts, e = hermesParent(context.Background(), tx, m, time.Unix(180, 0), nil)
	if e != nil || len(parts) != 1 || !parts[0].Partial || parts[0].End != 121000 {
		t.Fatal("interruption inflated duration", parts, e)
	}
	if _, err := tx.Exec("UPDATE messages SET display_kind=NULL,finish_reason='stop' WHERE id=4"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE messages SET tool_name='clarify' WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	parts, e = hermesParent(context.Background(), tx, m, time.Unix(180, 0), nil)
	if e != nil || len(parts) != 2 || parts[0].End != 110000 || parts[1].Start != 121000 {
		t.Fatal("included clarification wait", parts, e)
	}
}

func TestHermesCompressionIntervalUsesItsOwnBillingModel(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id,timestamp,role,tool_name);
 CREATE TABLE sessions(id,end_reason,ended_at);
 CREATE TABLE session_model_usage(session_id,task,model,api_call_count,first_seen,last_seen);
 INSERT INTO messages VALUES(1,'parent',120.0,'tool','terminal');
 INSERT INTO sessions VALUES('parent','compression',129.0);
 INSERT INTO session_model_usage VALUES
   ('parent','','gpt-5',1,128.9,129.0),
   ('parent','compression','gpt-4',1,128.9,129.0),
   ('parent','compression','gpt-3',1,110.0,110.0);`); err != nil {
		t.Fatal(err)
	}
	m := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{SessionID: "parent", Timestamp: time.Unix(110, 0)}}
	resume := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{SessionID: "successor", Timestamp: time.Unix(129, 0)}}
	part, ok := hermesCompressionInterval(context.Background(), tx, m, resume)
	if !ok || part.Start != 120000 || part.End != 129000 || part.Model != "gpt-4" || part.Usage != nil {
		t.Fatal(part, ok)
	}
	if _, err = tx.Exec("UPDATE session_model_usage SET last_seen=129.0 WHERE model='gpt-3'"); err != nil {
		t.Fatal(err)
	}
	next, ok := hermesCompressionInterval(context.Background(), tx, m, resume)
	if !ok || part.Start != next.Start || part.End != next.End || next.Model != "" || next.Usage != nil {
		t.Fatal(next, ok)
	}
}

func TestInstructionHermesCompressedReceipt(t *testing.T) {
	db, e := sql.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,created_source TEXT,source TEXT,started_at REAL,ended_at REAL,parent_session_id TEXT,end_reason TEXT);
 CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,timestamp REAL,role TEXT,content TEXT,tool_name TEXT,tool_call_id TEXT,display_kind TEXT,_compressed_summary INTEGER,finish_reason TEXT);
 INSERT INTO sessions VALUES ('s','tui','local',100,120,NULL,'compression'), ('c','tui','local',120,NULL,'s',NULL), ('worker','subagent','subagent',132,137,'c','agent_close');
 INSERT INTO messages VALUES
 (1,'s',101,'user','request',null,null,null,0,null),
 (2,'c',112,'user','[ASYNC DELEGATION BATCH COMPLETE — batch]',null,null,'async_delegation_complete',0,null),
 (3,'c',121,'user','earlier context',null,null,null,1,null),
 (4,'c',130,'user','[ASYNC DELEGATION BATCH COMPLETE — batch]',null,null,'async_delegation_complete',0,null),
 (5,'c',131,'assistant','',null,null,null,0,'tool_calls'),
 (6,'c',132,'tool','{"status":"dispatched","mode":"background","delegation_id":"next","goals":["job"],"live_transcripts":["ignored"]}','delegate_task','call',null,0,null),
 (7,'worker',132,'user','job',null,null,null,0,null),
 (8,'c',133,'assistant','',null,null,null,0,'stop'),
 (9,'c',138,'user','[ASYNC DELEGATION BATCH COMPLETE — next]',null,null,'async_delegation_complete',0,null),
 (10,'c',141,'assistant','',null,null,null,0,'stop'),
 (11,'c',144,'user','new subject',null,null,null,0,null),
 (12,'c',148,'assistant','',null,null,null,0,'stop');`)
	if e != nil {
		t.Fatal(e)
	}
	tx, _ := db.Begin()
	defer tx.Rollback()
	m := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: 1, SessionID: "s", Timestamp: time.Unix(101, 0)}}
	check := func(n int) {
		t.Helper()
		ops, spans, err := compressedHermesWork(context.Background(), tx, "", m, "ev", time.Unix(200, 0), []HermesExecution{{Delegation: "batch", CompletedMS: 128000}})
		if err != nil || len(ops) != n || len(spans) != 2*n {
			t.Fatal(err, ops, spans)
		}
		if n == 1 && (ops[0].Child != "worker" || ops[0].Evidence != "ev" || spans[0].Start != 130000 || spans[0].End != 133000 || spans[1].Start != 138000 || spans[1].End != 141000) {
			t.Fatal(ops, spans)
		}
	}
	check(1)
	for _, stmt := range []string{
		"UPDATE sessions SET end_reason='fork' WHERE id='s'",
		"UPDATE messages SET content='[ASYNC DELEGATION BATCH COMPLETE — other]' WHERE id=4",
		"INSERT INTO messages(id,session_id,timestamp,role) VALUES(13,'c',129,'user')",
		"INSERT INTO messages(id,session_id,timestamp,role) VALUES(14,'s',110,'user')",
		"INSERT INTO sessions VALUES ('fork','tui','local',120,NULL,'s',NULL)",
	} {
		if _, err := tx.Exec("SAVEPOINT mismatch;" + stmt); err != nil {
			t.Fatal(err)
		}
		check(0)
		if _, err := tx.Exec("ROLLBACK TO mismatch; RELEASE mismatch"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestVerifiedToolHandoffWithoutPendingDelegation(t *testing.T) {
	db, e := sql.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,created_source TEXT,source TEXT,started_at REAL,ended_at REAL,parent_session_id TEXT,end_reason TEXT);
 CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,timestamp REAL,role TEXT,content TEXT,tool_name TEXT,tool_call_id TEXT,display_kind TEXT,_compressed_summary INTEGER,finish_reason TEXT,message_uid TEXT);
 INSERT INTO sessions VALUES ('s','tui','local',100,120,NULL,'compression'), ('c','tui','local',120,NULL,'s',NULL), ('w','subagent','subagent',132,137,'c','agent_close');
 INSERT INTO messages VALUES
 (1,'s',101,'user','request',null,null,null,0,null,'ask'),
 (2,'s',112,'tool','', 'test','tool1',null,0,null,'uid'),
 (3,'c',121,'user','summary',null,null,null,1,null,'summary'),
 (4,'c',112,'tool','','test','tool1',null,0,null,'uid'),
 (5,'c',131,'assistant','',null,null,null,0,'tool_calls','assistant'),
 (6,'c',132,'tool','{"status":"dispatched","mode":"background","delegation_id":"next","goals":["job"],"live_transcripts":["ignored"]}','delegate_task','call',null,0,null,'dispatch'),
 (7,'w',132,'user','job',null,null,null,0,null,'goal'),
 (8,'c',133,'assistant','',null,null,null,0,'stop','stop'),
 (9,'c',138,'user','switch subject',null,null,null,0,null,'new');`)
	if e != nil {
		t.Fatal(e)
	}
	tx, e := db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	m := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: 1, SessionID: "s", Timestamp: time.Unix(101, 0)}}
	check := func(n int) {
		t.Helper()
		ops, spans, e := compressedHermesWork(context.Background(), tx, "", m, "ev", time.Unix(200, 0), nil)
		if e != nil || len(ops) != n || len(spans) != n || n == 1 && (spans[0].Start != 121000 || spans[0].End != 133000 || ops[0].Child != "w") {
			t.Fatal(e, ops, spans)
		}
	}
	check(1)
	for _, stmt := range []string{"UPDATE messages SET message_uid='other' WHERE id=4", "UPDATE messages SET tool_call_id='other' WHERE id=4", "UPDATE messages SET _compressed_summary=0 WHERE id=3", "INSERT INTO messages(id,session_id,timestamp,role) VALUES(10,'s',115,'user')", "UPDATE sessions SET end_reason='fork' WHERE id='s'", "UPDATE messages SET timestamp=131.5 WHERE id=9"} {
		if _, err := tx.Exec("SAVEPOINT mismatch;" + stmt); err != nil {
			t.Fatal(err)
		}
		if stmt == "UPDATE messages SET timestamp=131.5 WHERE id=9" {
			ops, _, err := compressedHermesWork(context.Background(), tx, "", m, "ev", time.Unix(200, 0), nil)
			if err != nil || len(ops) != 0 {
				t.Fatal("crossed fresh instruction", ops, err)
			}
		} else {
			check(0)
		}
		if _, err := tx.Exec("ROLLBACK TO mismatch; RELEASE mismatch"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCompressedTerminalReceiptMustBelongToParent(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,timestamp REAL,role TEXT,content TEXT,tool_name TEXT,tool_call_id TEXT,display_kind TEXT,_compressed_summary INTEGER,message_uid TEXT);
 INSERT INTO messages VALUES (1,'s',100,'user','job',null,null,null,0,'r'),
 (2,'s',108,'user','[ASYNC DELEGATION BATCH COMPLETE — job]',null,null,'async_delegation_complete',0,'a'),
 (3,'c',120,'user','summary',null,null,null,1,'b'),
 (4,'c',108,'user','[ASYNC DELEGATION BATCH COMPLETE — job]',null,null,'async_delegation_complete',0,'c');`)
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := db.Begin()
	defer tx.Rollback()
	for _, tc := range []struct {
		key      string
		ms       int64
		expected bool
	}{{"job", 107000, true}, {"other", 107000, false}, {"job", 112000, false}} {
		r, ok, e := hermesToolHandoff(context.Background(), tx, LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{SessionID: "s", ID: 1}}, "c", 119, time.Unix(160, 0), map[string]int64{tc.key: tc.ms})
		if e != nil || ok != tc.expected || ok && r.Timestamp.UnixMilli() != 120000 {
			t.Fatal(e, ok, r.ID)
		}
	}
}

func TestHermesClosedParentRequiresExclusiveAndReconciledUsage(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, e := db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	exec := func(q string) {
		if _, e := tx.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,parent_session_id TEXT,rewind_count,started_at,ended_at,end_reason,api_call_count,input_tokens,cache_read_tokens,cache_write_tokens,output_tokens,reasoning_tokens);
    CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id,timestamp,role,finish_reason,display_kind,_compressed_summary,compacted);
    CREATE TABLE session_model_usage(session_id,model,api_call_count,input_tokens,cache_read_tokens,cache_write_tokens,output_tokens,reasoning_tokens);
    INSERT INTO sessions VALUES('s',NULL,0,1,9,'closed',2,6,10,3,9,4);
    INSERT INTO messages VALUES(1,'s',2,'user',NULL,NULL,0,0),(2,'s',8,'assistant','stop',NULL,0,0);
    INSERT INTO session_model_usage VALUES('s','gpt-5',2,6,10,3,9,4)`)
	read := func() *HermesOwnedUsage {
		return hermesOwnedUsage(context.Background(), tx, "s", &LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: 1}}, time.Unix(10, 0))
	}
	if v := read(); v == nil || v.Model != "gpt-5" || v.Counters[3] != 9 {
		t.Fatalf("isolated parent %v", v)
	}
	for _, q := range []string{"UPDATE sessions SET ended_at=NULL", "UPDATE sessions SET rewind_count=1", "UPDATE session_model_usage SET input_tokens=100", "UPDATE sessions SET parent_session_id='p'", "UPDATE messages SET compacted=1", "INSERT INTO messages VALUES(3,'s',3,'user',NULL,NULL,0,0)"} {
		exec("SAVEPOINT changed")
		exec(q)
		if read() != nil {
			t.Fatalf("ambiguous usage after %s", q)
		}
		exec("ROLLBACK TO changed;RELEASE changed")
	}
	exec("ALTER TABLE session_model_usage ADD COLUMN task TEXT NOT NULL DEFAULT ''")
	exec("INSERT INTO session_model_usage VALUES('s','other',1,3,2,0,8,0,'background_review')")
	if v := read(); v == nil || v.Model != "gpt-5" || v.Counters != [5]int64{6, 10, 3, 9, 4} {
		t.Fatal("auxiliary accounting contaminated main usage")
	}
	exec("UPDATE session_model_usage SET input_tokens=3 WHERE task=''")
	if read() != nil {
		t.Fatal("background usage must not repair inconsistent totals")
	}
	exec("UPDATE session_model_usage SET api_call_count=1,cache_read_tokens=4,cache_write_tokens=2,output_tokens=3,reasoning_tokens=1 WHERE task=''")
	exec("INSERT INTO session_model_usage VALUES('s','gpt-5-mini',1,3,6,1,6,3,'')")
	v := read()
	if v == nil || v.Model != "" || v.Counters != [5]int64{6, 10, 3, 9, 4} ||
		len(v.ByModel) != 2 || v.ByModel["gpt-5"] != [5]int64{3, 4, 2, 3, 1} ||
		v.ByModel["gpt-5-mini"] != [5]int64{3, 6, 1, 6, 3} {
		t.Fatalf("incorrect native model breakdown: %+v", v)
	}
}

func TestHermesCallbackUsageBindsTheDispatchWithoutMeasuredTime(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.Exec(`
CREATE TABLE sessions(id TEXT PRIMARY KEY,parent_session_id TEXT,created_source,rewind_count,started_at,ended_at,end_reason,api_call_count,input_tokens,cache_read_tokens,cache_write_tokens,output_tokens,reasoning_tokens);
CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id,timestamp,role,finish_reason,display_kind,_compressed_summary,compacted,content,tool_name,tool_calls,tool_call_id,message_uid);
CREATE TABLE session_model_usage(session_id,model,api_call_count,input_tokens,cache_read_tokens,cache_write_tokens,output_tokens,reasoning_tokens,task);
INSERT INTO sessions VALUES ('s',NULL,'tui',0,1,10,'closed',3,6,10,0,9,4);
INSERT INTO session_model_usage VALUES ('s','gpt-6-sol',3,6,10,0,9,4,'');
INSERT INTO messages VALUES
 (1,'s',2,'user',NULL,NULL,0,0,'run the job',NULL,NULL,NULL,'u1'),
 (2,'s',3,'assistant','tool_calls',NULL,0,0,NULL,NULL,'[{"id":"call-start"}]',NULL,'a1'),
 (3,'s',4,'tool',NULL,NULL,0,0,'{"session_id":"proc_fixture","notify_on_complete":true,"exit_code":0}','terminal',NULL,'call-start','t1'),
 (4,'s',5,'user',NULL,NULL,0,0,'review another change',NULL,NULL,NULL,'u2'),
 (5,'s',6,'assistant','stop',NULL,0,0,'reviewed',NULL,NULL,NULL,'a2'),
 (6,'s',7,'user',NULL,'process_complete',0,0,'[IMPORTANT: Background process proc_fixture completed]',NULL,NULL,NULL,'system'),
 (7,'s',8,'assistant','stop',NULL,0,0,'job complete',NULL,NULL,NULL,'a3');
`)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	links := map[string]map[int64]string{"s": {1: "launch request", 4: "later request"}}
	owner, err := hermesCallbackOwner(ctx, tx, "s", 6, links["s"])
	if err != nil || owner != "launch request" {
		t.Fatalf("callback ownership: %q %v", owner, err)
	}
	read := func() *HermesSessionUsage {
		t.Helper()
		v, err := hermesSessionUsage(ctx, tx, "s", time.Unix(1, 0), time.Unix(11, 0), links, nil)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if result := read(); result == nil || len(result.Evidence) != 2 || result.Usage.Counters != [5]int64{6, 10, 0, 9, 4} {
		t.Fatalf("verified usage was tied to timing: %+v", result)
	}
	if _, err := tx.Exec("UPDATE messages SET tool_call_id='unrelated-call' WHERE id=3"); err != nil {
		t.Fatal(err)
	}
	if result := read(); result != nil {
		t.Fatalf("unverified callback was charged: %+v", result)
	}
}

func TestHermesPredecessorSkipsProvenRetryButStopsAtUnlinkedHuman(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.Exec(`
CREATE TABLE sessions(id TEXT PRIMARY KEY,parent_session_id TEXT,created_source,end_reason,rewind_count,started_at);
CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id,timestamp,role,finish_reason,display_kind,_compressed_summary,compacted,content);
INSERT INTO sessions VALUES ('parent',NULL,'tui','compression',0,1),('child','parent','tui','',0,6);
INSERT INTO messages VALUES
 (1,'parent',2,'user',NULL,NULL,0,0,'start'),
 (2,'parent',3,'assistant','incomplete',NULL,0,0,''),
 (3,'parent',4,'user',NULL,NULL,0,0,'[System: Your previous response contained only internal reasoning and never produced a visible answer or tool call. Do not keep thinking. Produce your final answer as plain text now (or make the tool call you were planning).]');
`)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	links := map[string]map[int64]string{"parent": {1: "original"}}
	result, err := hermesPredecessor(ctx, tx, "parent", links)
	if err != nil || result != "original" {
		t.Fatalf("known retry hid the predecessor: %q %v", result, err)
	}
	if _, err := tx.Exec("INSERT INTO messages VALUES (4,'parent',5,'user',NULL,NULL,0,0,'another genuine request')"); err != nil {
		t.Fatal(err)
	}
	result, err = hermesPredecessor(ctx, tx, "parent", links)
	if err != nil || result != "" {
		t.Fatalf("unlinked genuine request was skipped: %q %v", result, err)
	}
}

func TestSessionUsageRequiresCompleteNativeOwnership(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(q string) {
		t.Helper()
		if _, e := tx.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,parent_session_id TEXT,created_source,rewind_count,started_at,ended_at,end_reason,api_call_count,input_tokens,cache_read_tokens,cache_write_tokens,output_tokens,reasoning_tokens);
 CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id,timestamp,role,finish_reason,display_kind,_compressed_summary,compacted);
 CREATE TABLE session_model_usage(session_id,model,api_call_count,input_tokens,cache_read_tokens,cache_write_tokens,output_tokens,reasoning_tokens,task);
 INSERT INTO sessions VALUES ('p',NULL,'tui',0,1,3,'compression',1,2,3,4,5,1),('s','p','tui',0,3,9,'compression',2,6,10,3,9,4);
 INSERT INTO messages VALUES(1,'p',2,'user',NULL,NULL,0,0),(2,'s',4,'assistant','stop',NULL,0,0),(3,'s',5,'user',NULL,NULL,0,0),(4,'s',8,'assistant','tool_calls',NULL,0,0);
 INSERT INTO session_model_usage VALUES('s','gpt-6-sol',2,6,10,3,9,4,''),('s','other',2,99,99,0,1,0,'compression')`)
	links := map[string]map[int64]string{"s": {3: "direct"}, "p": {1: "previous"}}
	parts := []HermesInterval{{Start: 3000, End: 4000, Evidence: "previous"}, {Start: 5000, End: 8000, Evidence: "direct"}}
	read := func(spans []HermesInterval) *HermesSessionUsage {
		v, err := hermesSessionUsage(context.Background(), tx, "s", time.Unix(1, 0), time.Unix(10, 0), links, spans)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := read(parts); v == nil || v.ClosedMS != 9000 || len(v.Evidence) != 2 || v.Usage.Model != "gpt-6-sol" || v.Usage.Counters != [5]int64{6, 10, 3, 9, 4} {
		t.Fatalf("closed usage %+v", v)
	}
	exec("SAVEPOINT legacy")
	exec("ALTER TABLE sessions ADD COLUMN source TEXT")
	exec("UPDATE sessions SET created_source=NULL,source='cli',parent_session_id=NULL WHERE id='s'")
	exec("UPDATE messages SET role='user',finish_reason=NULL WHERE id=2")
	exec("INSERT INTO messages VALUES(5,'s',4.5,'assistant','stop',NULL,0,0)")
	links["s"][2] = "previous"
	parts[0].End = 4500
	if read(parts) == nil {
		t.Fatal("closed legacy root not recovered")
	}
	if v := read(nil); v == nil || len(v.Evidence) != 2 {
		t.Fatal("verified native inputs and main responses need no measured intervals")
	}
	delete(links["s"], 2)
	if read(nil) != nil {
		t.Fatal("incomplete native ownership charged a session bill")
	}
	links["s"][2] = "previous"
	exec("UPDATE sessions SET source='subagent' WHERE id='s'")
	if read(parts) != nil {
		t.Fatal("child accepted as legacy root")
	}
	exec("UPDATE sessions SET source='cli',parent_session_id='p' WHERE id='s'")
	if read(parts) != nil {
		t.Fatal("legacy child accepted as root")
	}
	exec("ROLLBACK TO legacy")
	delete(links["s"], 2)
	parts[0].End = 4000
	exec("SAVEPOINT steering")
	exec("INSERT INTO messages VALUES(5,'s',8.5,'user',NULL,'steer',0,0)")
	if read(parts) != nil {
		t.Fatal("unverified steering admitted")
	}
	links["s"][5] = "steered"
	if v := read(parts); v == nil || len(v.Evidence) != 3 || v.Evidence[2] != "steered" {
		t.Fatal("verified dependency without a separate interval lost")
	}
	exec("SAVEPOINT immediate")
	exec("INSERT INTO messages VALUES(7,'s',8.7,'assistant','stop',NULL,0,0);UPDATE sessions SET api_call_count=3 WHERE id='s';UPDATE session_model_usage SET api_call_count=3 WHERE task=''")
	if v := read(parts); v == nil || len(v.Evidence) != 3 {
		t.Fatal("terminal answer after a verified steer needs no synthetic time")
	}
	exec("INSERT INTO messages VALUES(6,'s',8.6,'assistant',NULL,'hidden',0,0)")
	if read(parts) != nil {
		t.Fatal("crossed an interruption")
	}
	exec("ROLLBACK TO immediate; RELEASE immediate")
	exec("INSERT INTO messages VALUES(6,'p',2.5,'user',NULL,'steer',0,0)")
	if read(parts) != nil {
		t.Fatal("skipped unverified predecessor")
	}
	links["p"][6] = "redirect"
	if v := read(parts); v == nil || len(v.Evidence) != 4 {
		t.Fatal("missing compression dependency")
	}
	delete(links["p"], 6)
	delete(links["s"], 5)
	exec("ROLLBACK TO steering; RELEASE steering")
	exec("SAVEPOINT charged")
	exec("UPDATE messages SET finish_reason='incomplete' WHERE id=2; INSERT INTO messages VALUES(9,'s',6,'assistant',NULL,'hidden',0,0)")
	if read(parts) == nil {
		t.Fatal("incomplete response with a verified counter was dropped")
	}
	exec("UPDATE sessions SET api_call_count=3 WHERE id='s';UPDATE session_model_usage SET api_call_count=3 WHERE task=''")
	if read(parts) != nil {
		t.Fatal("unobserved API call was silently charged")
	}
	exec("ROLLBACK TO charged; RELEASE charged")
	exec("SAVEPOINT snapshot")
	exec("ALTER TABLE session_model_usage ADD COLUMN first_seen REAL; ALTER TABLE session_model_usage ADD COLUMN last_seen REAL;UPDATE session_model_usage SET first_seen=4,last_seen=8.05;UPDATE sessions SET ended_at=NULL WHERE id='s'; UPDATE messages SET finish_reason='stop' WHERE id=4")
	if v := read(parts); v == nil || v.SnapshotMS != 8050 || v.ClosedMS != 0 {
		t.Fatalf("invalid provisional evidence %+v", v)
	}
	exec("INSERT INTO messages VALUES(8,'s',9,'user',NULL,NULL,0,0)")
	if read(parts) != nil {
		t.Fatal("a growing session kept a stale snapshot")
	}
	exec("ROLLBACK TO snapshot; RELEASE snapshot")
	exec("SAVEPOINT restored")
	exec("INSERT INTO messages VALUES(8,'s',3,'assistant','tool_calls',NULL,1,0)")
	if read(parts) == nil {
		t.Fatal("synthetic resume marker changed the main API count")
	}
	exec("UPDATE messages SET timestamp=6 WHERE id=8")
	if read(parts) != nil {
		t.Fatal("unverified summary counted as handoff")
	}
	exec("ROLLBACK TO restored; RELEASE restored")
	if read(parts[1:]) != nil {
		t.Fatal("missing inherited execution")
	}
	for _, change := range []string{
		"UPDATE sessions SET ended_at=NULL WHERE id='s'",
		"UPDATE sessions SET end_reason='closed' WHERE id='p'",
		"UPDATE sessions SET rewind_count=1 WHERE id='s'",
		"UPDATE messages SET finish_reason=NULL WHERE id=2",
		"INSERT INTO messages VALUES(5,'s',6,'user',NULL,NULL,0,0)",
		"INSERT INTO messages VALUES(6,'s',2,'user',NULL,NULL,0,0)",
		"INSERT INTO messages VALUES(7,'s',7,'assistant','stop',NULL,0,0)",
		"UPDATE session_model_usage SET output_tokens=20 WHERE task=''",
		"UPDATE sessions SET ended_at=10 WHERE id='s'",
		"INSERT INTO sessions SELECT 'branch',parent_session_id,created_source,0,3,9,'closed',2,6,10,3,9,4 FROM sessions WHERE id='s'",
	} {
		exec("SAVEPOINT changed")
		exec(change)
		if read(parts) != nil {
			t.Errorf("unsafe after %s", change)
		}
		exec("ROLLBACK TO changed;RELEASE changed")
	}
}

func TestNativeCompressionIdentity(t *testing.T) {
	db, _ := hermesPageTestDB(t,
		"CREATE TABLE sessions(id TEXT PRIMARY KEY, started_at REAL, parent_session_id TEXT, created_source TEXT,end_reason TEXT)",
		"CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,message_uid TEXT,timestamp REAL,display_kind TEXT,_compressed_summary INTEGER,content TEXT)",
		"INSERT INTO sessions VALUES ('a',100,NULL,'tui','compression'),('b',120,'a','tui','compression'),('c',140,'b','tui',NULL),('worker',111,'a','subagent',NULL)",
		"INSERT INTO messages VALUES (1,'a','user','u',110,NULL,0,'same'),(2,'b','user','u',110,NULL,0,'same'),(3,'c','user','u',110,NULL,0,'same'),(4,'c','user','v',150,NULL,0,'same'),(5,'worker','user','w',112,NULL,0,'same')")
	check := func(id int64, sid, uid string, ts, want int64) {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		m, ok, err := hermesOriginal(context.Background(), tx, LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: id, SessionID: sid, MessageUID: uid, Timestamp: time.Unix(ts, 0)}})
		if err != nil || ok != (want != 0) || ok && m.ID != want {
			t.Fatal(id, m.ID, ok, err)
		}
	}
	for i := 0; i < 2; i++ {
		check(2, "b", "u", 110, 1)
		check(3, "c", "u", 110, 1)
		check(4, "c", "v", 150, 4)
		check(5, "worker", "w", 112, 5)
	}
	if _, err := db.Exec("UPDATE messages SET message_uid='replaced' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	check(3, "c", "u", 110, 0)
}

func TestAssistantCompressionBoundary(t *testing.T) {
	db, _ := hermesPageTestDB(t,
		"CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,message_uid TEXT,timestamp REAL,display_kind TEXT,_compressed_summary INTEGER,content TEXT,tool_name TEXT,tool_call_id TEXT)",
		"INSERT INTO messages VALUES (1,'a','user','u',110,NULL,0,'start',NULL,NULL),(2,'a','tool','step',118,NULL,0,'','read','call'),(3,'b','assistant','summary',120.01,NULL,1,'',NULL,NULL),(4,'b','tool','step',118,NULL,0,'','read','call')")
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	m := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: 1, SessionID: "a", Timestamp: time.Unix(110, 0)}}
	check := func(want bool) {
		t.Helper()
		next, ok, e := hermesToolHandoff(context.Background(), tx, m, "b", 120, time.Unix(150, 0), nil)
		if e != nil || ok != want || ok && next.ID != 3 {
			t.Fatal(ok, next.ID, e)
		}
	}
	check(true)
	if _, err = tx.Exec("UPDATE messages SET tool_call_id='different' WHERE id=4"); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestHermesLifecycleAndInterruptedWork(t *testing.T) {
	db, e := sql.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	tx, e := db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	exec := func(q string) {
		t.Helper()
		if _, e := tx.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	exec(`CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id,role,timestamp,finish_reason,display_kind,content,tool_name,tool_call_id,message_uid,compacted DEFAULT 0,_compressed_summary DEFAULT 0);
 INSERT INTO messages(id,session_id,role,timestamp,finish_reason,display_kind,content,tool_name,tool_call_id,message_uid) VALUES
 (1,'s','user',100,NULL,NULL,'request',NULL,NULL,'u'),
 (2,'s','assistant',103,NULL,'failed_turn','',NULL,NULL,'a'),
 (3,'w','user',104,NULL,NULL,'job',NULL,NULL,'x'),
 (4,'w','assistant',108,'stop',NULL,'',NULL,NULL,'y')`)
	ctx := context.Background()
	m := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: 1, SessionID: "s", Timestamp: time.Unix(100, 0)}}
	parts := func() []HermesInterval {
		v, e := hermesParent(ctx, tx, m, time.Unix(200, 0), nil)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	if len(parts()) != 0 {
		t.Fatal("failed input gained execution")
	}
	if n := hermesWorkerLifecycle(ctx, tx, "w", 104, 108.25); n == nil || *n != 4250 {
		t.Fatal("worker lifecycle")
	}
	if hermesWorkerLifecycle(ctx, tx, "w", 104, 125) != nil {
		t.Fatal("idle lifetime charged")
	}
	exec("UPDATE messages SET tool_name='ask_user' WHERE id=4")
	if hermesWorkerLifecycle(ctx, tx, "w", 104, 108.25) != nil {
		t.Fatal("human wait charged")
	}
	exec(`UPDATE messages SET role='tool',tool_name='terminal',tool_call_id='call',display_kind=NULL,content='{"session_id":"proc_demo","exit_code":0,"notify_on_complete":true}' WHERE id=2;
 INSERT INTO messages(id,session_id,role,timestamp,finish_reason,display_kind,content,message_uid) VALUES
 (5,'s','assistant',105,'stop',NULL,'','b'),(6,'s','user',130,NULL,'process_complete','[IMPORTANT: Background process proc_demo completed normally','n'),
 (7,'s','assistant',132,'stop',NULL,'','z'),(8,'s','user',100,NULL,NULL,'request','u')`)
	if v := parts(); len(v) != 2 || v[0].End != 105000 || v[1].Start != 130000 || v[1].End != 132000 {
		t.Fatal(v)
	}
	exec("UPDATE messages SET content='[IMPORTANT: Background process proc_other completed normally' WHERE id=6")
	if len(parts()) != 1 {
		t.Fatal("foreign completion reopened execution")
	}
	exec("UPDATE messages SET message_uid='other' WHERE id=8")
	if len(parts()) != 0 {
		t.Fatal("distinct request suppressed")
	}
}

func TestHermesRepeatedSteeringOwnership(t *testing.T) {
	db, e := sql.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	tx, e := db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	_, e = tx.Exec(`CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id DEFAULT 'x',timestamp,role,display_kind,finish_reason,tool_name,tool_call_id,content,_compressed_summary DEFAULT 0,message_uid);
 INSERT INTO messages(id,timestamp,role,display_kind,finish_reason,tool_name,tool_call_id,content) VALUES
 (1,10,'user',NULL,NULL,NULL,NULL,'launch'),
 (2,11,'tool',NULL,NULL,'terminal','a','{"status":"yielded_to_background","exit_code":null,"notify_on_complete":true,"session_id":"proc_demo"}'),
 (3,12,'user','steer',NULL,NULL,NULL,'change'),
 (4,15,'assistant',NULL,'tool_calls',NULL,NULL,''),
 (5,16,'tool',NULL,NULL,'read','b',''),
 (6,18,'user','steer',NULL,NULL,NULL,'again'),
 (7,20,'assistant',NULL,'stop',NULL,NULL,''),
 (8,22,'user','process_complete',NULL,NULL,NULL,'[IMPORTANT: Background process proc_demo ended]'),
 (9,24,'assistant',NULL,'stop',NULL,NULL,'')`)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	end := time.Unix(30, 0)
	read := func(id, ts int64) []HermesInterval {
		m := LocalHermesDateMessage{LocalHermesRow: LocalHermesRow{ID: id, SessionID: "x", Timestamp: time.Unix(ts, 0)}, DisplayKind: sql.NullString{String: "steer", Valid: true}}
		parts, err := hermesParent(ctx, tx, m, end, nil)
		if err != nil {
			t.Fatal(err)
		}
		return parts
	}
	if v := read(3, 12); len(v) != 1 || v[0].Start != 15000 || v[0].End != 16000 || !v[0].Partial {
		t.Fatal(v)
	}
	if v := read(6, 18); len(v) > 0 {
		t.Fatal("invented interval", v)
	}
	var parts []HermesInterval
	check := func() {
		if err := steeredProcessReceipts(ctx, tx, "x", "x", 1, 3, "first", "second", nil, end, &parts); err != nil {
			t.Fatal(err)
		}
	}
	check()
	check()
	if len(parts) != 1 || parts[0].Evidence != "first" || parts[0].Start != 22000 || parts[0].End != 24000 {
		t.Fatal(parts)
	}
	parts = nil
	if _, e = tx.Exec("UPDATE messages SET content='{}' WHERE id=2"); e != nil {
		t.Fatal(e)
	}
	check()
	if len(parts) != 0 {
		t.Fatal("unproved launch", parts)
	}
}

func TestHermesWorkerLaunchEffortRequiresExactClosedMainScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,model TEXT,source TEXT,created_source TEXT,parent_session_id TEXT,
 model_config TEXT,started_at REAL,ended_at REAL,end_reason TEXT,runtime_generation INTEGER,rewind_count INTEGER,
 billing_provider TEXT,billing_base_url TEXT,billing_mode TEXT,api_call_count INTEGER);
 CREATE TABLE messages(session_id TEXT,role TEXT,display_kind TEXT,_compressed_summary INTEGER);
 CREATE TABLE session_model_usage(session_id TEXT,model TEXT,task TEXT,billing_provider TEXT,billing_base_url TEXT,
 billing_mode TEXT,api_call_count INTEGER,first_seen REAL,last_seen REAL);
 INSERT INTO sessions VALUES('worker','model','subagent','subagent','parent',
 '{"_delegate_from":"parent","reasoning_config":{"enabled":true,"effort":"medium"}}',
 100,120,'agent_close',0,0,'provider','','subscription',2);
 INSERT INTO messages VALUES('worker','user',NULL,0);
 INSERT INTO session_model_usage VALUES('worker','model','','provider','','subscription',2,104,117);`)
	if err != nil {
		t.Fatal(err)
	}
	check := func(expected string) {
		t.Helper()
		var got string
		err := ReadHermesWorkerReasoning(context.Background(), path, time.Unix(90, 0), time.Unix(150, 0),
			func(id, model, effort string, end int64) {
				if id != "worker" || model != "model" || end != 120000 || got != "" {
					t.Fatalf("unexpected proof %s %s %d", id, model, end)
				}
				got = effort
			})
		if err != nil || got != expected {
			t.Fatalf("effort=%q expected=%q err=%v", got, expected, err)
		}
	}
	check("medium")
	for _, mutation := range []struct{ write, clean string }{
		{"UPDATE sessions SET runtime_generation=1", "UPDATE sessions SET runtime_generation=0"},
		{"INSERT INTO messages VALUES('worker','user','steer',0)", "DELETE FROM messages WHERE display_kind='steer'"},
		{"INSERT INTO session_model_usage VALUES('worker','fallback','','provider','','subscription',1,110,113)", "DELETE FROM session_model_usage WHERE model='fallback'"},
		{"INSERT INTO sessions(id,parent_session_id) VALUES('successor','worker')", "DELETE FROM sessions WHERE id='successor'"},
		{"UPDATE sessions SET source='local'", "UPDATE sessions SET source='subagent'"},
	} {
		if _, err := db.Exec(mutation.write); err != nil {
			t.Fatal(err)
		}
		check("")
		if _, err := db.Exec(mutation.clean); err != nil {
			t.Fatal(err)
		}
		check("medium")
	}
}
