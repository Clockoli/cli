package strategyd

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	_ "modernc.org/sqlite"
)

func TestHermesSelectedReadsOnlyNativeLineage(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "native.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, query := range []string{
		`create table sessions(id text primary key,parent_session_id text,source text,created_source text,title text,end_reason text,started_at real,ended_at real,rewind_count integer)`,
		`create table messages(id integer primary key,session_id text,role text,message_uid text,timestamp real,content text,tool_call_id text,tool_calls text,display_kind text,_compressed_summary integer)`,
		`create index messages_session on messages(session_id,timestamp)`,
		`insert into sessions values('parent',null,'local','tui','Parent','compression',1,4,0),('child','parent','local','tui','Child','',5,null,0),('other',null,'local','tui','Unrelated','',5,null,0)`,
		`insert into messages values(1,'parent','user','u1',2,'Start work',null,null,null,0),(2,'child','user','u2',6,'Continue work',null,null,null,0),(3,'other','user','u3',6,'Private request',null,null,null,0)`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	all, err := readThreads(context.Background(), db, 10, nil)
	if err != nil || len(all) != 3 {
		t.Fatalf("full retrospective projection: %d %v", len(all), err)
	}
	selected, err := readThreads(context.Background(), db, 10, []string{"child"})
	if err != nil || len(selected) != 2 {
		t.Fatalf("selected native lineage: %d %v", len(selected), err)
	}
	for _, thread := range selected {
		if thread.id == "other" || len(thread.rows) != 1 {
			t.Fatalf("unrelated message entered selected projection: %+v", thread)
		}
	}
	if _, err := readThreads(context.Background(), db, 10, []string{"missing"}); err == nil {
		t.Fatal("missing selected session was silently ignored")
	}
	fullTurns, err := Hermes(context.Background(), db, nil, 0, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	selectedTurns, err := HermesSelected(context.Background(), tx, nil, 0, 0, 10, []string{"child"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var expected []HermesTurn
	for _, turn := range fullTurns {
		if turn.Session != "other" {
			expected = append(expected, turn)
		}
	}
	if !reflect.DeepEqual(selectedTurns, expected) {
		t.Fatalf("selected lineage changed frozen reconstruction: selected=%+v full=%+v", selectedTurns, expected)
	}
}

func TestHermesNativeCompressionKeepsOriginalIdentityAndSeparatesForks(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "native.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE sessions(id TEXT PRIMARY KEY,parent_session_id TEXT,source TEXT,created_source TEXT,title TEXT,end_reason TEXT,started_at REAL,ended_at REAL,rewind_count INTEGER,model_config TEXT);
CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,message_uid TEXT,timestamp REAL,content TEXT,tool_call_id TEXT,tool_calls TEXT,display_kind TEXT,_compressed_summary INTEGER);
INSERT INTO sessions VALUES('origin',NULL,'local','tui','Original task','',1,NULL,0,NULL);
INSERT INTO messages VALUES(1,'origin','user','uid-1',2,'Start implementing',NULL,NULL,NULL,0);
`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	before, err := HermesSelected(ctx, db, nil, 0, 0, 12, []string{"origin"})
	if err != nil || len(before) != 1 {
		t.Fatalf("before compression: %+v, %v", before, err)
	}
	if _, err := db.Exec(`
UPDATE sessions SET end_reason='compression',ended_at=4 WHERE id='origin';
INSERT INTO sessions VALUES
('child','origin','local','tui','Continued task','',4,NULL,0,'{"_branched_from":"an-older-parent"}'),
('fork','origin','local','tui','Different task','',5,NULL,0,'{"_branched_from":"origin"}'),
('reset','origin','local','tui','New conversation','',5,NULL,0,'{"_reset_from":"origin"}');
INSERT INTO messages VALUES
(2,'child','user','uid-1',2,'Start implementing',NULL,NULL,NULL,0),
(3,'child','user','uid-2',6,'Continue implementing',NULL,NULL,NULL,0),
(4,'fork','user','uid-3',7,'Review another task',NULL,NULL,NULL,0),
(5,'reset','user','uid-4',8,'Ask a personal question',NULL,NULL,NULL,0),
(6,'fork','user','uid-1',2,'Start implementing',NULL,NULL,NULL,0);
`); err != nil {
		t.Fatal(err)
	}
	after, err := HermesSelected(ctx, db, nil, 0, 0, 12, []string{"child"})
	if err != nil || len(after) != 2 {
		t.Fatalf("after compression: %+v, %v", after, err)
	}
	if after[0].UID != before[0].UID || after[0].At != before[0].At || after[0].Session != before[0].Session || after[0].Ordinal != before[0].Ordinal ||
		after[1].Root != before[0].Root || after[1].Session != "child" {
		t.Fatalf("copy replaced the original or detached the successor: before=%+v after=%+v", before, after)
	}
	for _, branch := range []string{"fork", "reset"} {
		turns, err := HermesSelected(ctx, db, nil, 0, 0, 12, []string{branch})
		if err != nil || len(turns) != 1 || turns[0].Root != branch {
			t.Fatalf("independent conversation inherited a task context: %+v %v", turns, err)
		}
	}
}
