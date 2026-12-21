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
