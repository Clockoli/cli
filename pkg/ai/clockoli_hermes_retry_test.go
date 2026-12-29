//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	_ "modernc.org/sqlite"
	"testing"
)

func TestHermesFoldedRetry(t *testing.T) {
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
	_, e = tx.Exec(`CREATE TABLE messages(id integer primary key,session_id default 's',role,finish_reason,content,timestamp,display_kind,platform_message_id,display_metadata,active default 1,compacted default 0,_compressed_summary default 0,codex_reasoning_items);
 INSERT INTO messages(id,role,finish_reason,content,timestamp,codex_reasoning_items) VALUES
 (1,'assistant','tool_calls','',1,NULL),(2,'assistant','incomplete','',2,'[{"type":"reasoning"}]'),
 (3,'user',NULL,'[System: Your previous response contained only internal reasoning and never produced a visible answer or tool call. Do not keep thinking. Produce your final answer as plain text now (or make the tool call you were planning).]',3,NULL),
 (4,'assistant','stop','result',4,NULL)`)
	if e != nil {
		t.Fatal(e)
	}
	for _, mutation := range []string{"", "platform_message_id='input'", "codex_reasoning_items='[]'", "active=0", "content='unrelated'", "finish_reason='incomplete'", "compacted=1"} {
		if _, e = tx.Exec("SAVEPOINT test"); e != nil {
			t.Fatal(e)
		}
		if mutation != "" {
			if _, e = tx.Exec("UPDATE messages SET " + mutation); e != nil {
				t.Fatal(e)
			}
		}
		if hermesFoldedRetry(context.Background(), tx, 3, 0) != (mutation == "") {
			t.Fatal(mutation)
		}
		if _, e = tx.Exec("ROLLBACK TO test"); e != nil {
			t.Fatal(e)
		}
	}
}
