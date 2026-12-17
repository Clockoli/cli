package hermesinput

import (
	"context"
	"database/sql"
	"github.com/google/uuid"
	_ "modernc.org/sqlite"
	"strings"
	"testing"
)

func TestHermesGatewayReceipt(t *testing.T) {
	db, e := sql.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	owner := uuid.NewSHA1(uuid.NameSpaceURL, []byte(`["local", null, null, "local-a0", null, "10000000000040008000000000000000"]`)).String()
	_, e = db.Exec(`CREATE TABLE sessions(id,source,created_source,origin_json,rewind_count,parent_session_id,started_at);
 CREATE TABLE messages(id,session_id,timestamp,role,display_kind,_compressed_summary,message_uid,active,compacted,platform_message_id,display_metadata,content);
 CREATE TABLE session_admissions(admission_id,target_session_id,intent,status,outcome,principal_id,payload_json);
 INSERT INTO sessions VALUES('s','local','unknown','{"platform":"local","chat_type":"dm","chat_id":"local-a0","user_id":"uid:42"}',0,NULL,1);
 INSERT INTO session_admissions VALUES('10000000000040008000000000000000','s','queue','terminal','completed','uid:42','{"text":"Northwind","attachments_v1":[{}]}');
 INSERT INTO messages VALUES(1,'s',2,'user',NULL,0,'u',1,0,'10000000000040008000000000000000',?,'Northwind'||char(10)||'[image]')`, `{"gateway_input_owner":"`+owner+`"}`)
	if e != nil {
		t.Fatal(e)
	}
	for _, mutation := range []string{"", "UPDATE sessions SET source='subagent'", "UPDATE sessions SET created_source='import'", "UPDATE sessions SET parent_session_id='x'", "UPDATE messages SET role='assistant'", "UPDATE messages SET display_kind='internal_notification'", "UPDATE messages SET _compressed_summary=1", "UPDATE messages SET active=0", "UPDATE messages SET display_metadata='{}'", "UPDATE messages SET content='another'", "UPDATE session_admissions SET principal_id='automation:x'", `UPDATE session_admissions SET payload_json='{"text":"Northwind","local_automation_v1":true}'`, "INSERT INTO messages SELECT * FROM messages"} {
		tx, e := db.Begin()
		if e != nil {
			t.Fatal(e)
		}
		if mutation != "" {
			if _, e = tx.Exec(mutation); e != nil {
				t.Fatal(e)
			}
		}
		proof, e := Deliveries(context.Background(), tx, "s", 1, 3)
		if e != nil || proof[1] != (mutation == "") {
			t.Fatalf("%q %v %v", mutation, proof, e)
		}
		tx.Rollback()
	}
}

func TestHermesSteer(t *testing.T) {
	db, e := sql.Open("sqlite", ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`CREATE TABLE sessions(id,source,created_source,rewind_count,started_at,last_activity_at);
 CREATE TABLE messages(id,session_id,role,display_kind,_compressed_summary,message_uid,timestamp,finish_reason,content);
 INSERT INTO sessions VALUES('s','local','tui',0,1,10);
 INSERT INTO messages VALUES(1,'s','user',NULL,0,'q',2,NULL,'first'),(2,'s','tool',NULL,0,'t',3,NULL,''),(3,'s','user','steer',0,'v',5,NULL,?)`, opening+"change\ncourse"+closing)
	if e != nil {
		t.Fatal(e)
	}
	line := "# 1970-01-01 00:00:04.000\n+change\n+course\n"
	for _, history := range []string{line, "", line + line, strings.Replace(line, "04.", "07.", 1), strings.Replace(line, "course", "ship", 1), line} {
		v, e := Steering(context.Background(), db, strings.NewReader(history), 0, 11)
		if e != nil || len(v) > 1 || (len(v) == 1) != (history == line) || len(v) == 1 && (v[0].ID != 3 || v[0].Parent != 1) {
			t.Fatal(v, e)
		}
	}
	if _, e = db.Exec("UPDATE sessions SET source='subagent'"); e != nil {
		t.Fatal(e)
	}
	if v, e := Steering(context.Background(), db, strings.NewReader(line), 0, 11); e != nil || len(v) > 0 {
		t.Fatal(v, e)
	}
}
