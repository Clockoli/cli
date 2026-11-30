package activitycollect

import (
	"context"
	"database/sql"
	"testing"
)

func TestHermesConflictingUIDCopiesAcrossPages(t *testing.T) {
	s, db, src, storage := hermesFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`); err != nil {
		t.Fatal(err)
	}
	for id := 1; id <= 259; id++ {
		uid, role, stamp := "", "assistant", int64(1795626000)
		if id == 1 || id == 2 || id >= 257 {
			uid = "private-copy"
		}
		if id == 257 {
			role = "tool"
		}
		if id == 258 {
			stamp++
		}
		if _, err := db.Exec(`INSERT INTO messages(id,session_id,role,timestamp,message_uid) VALUES(?,?,?,?,?)`, id, "private-session", role, stamp, uid); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := sql.Open("sqlite", storage)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	var prior []string
	for run := 0; run < 2; run++ {
		out, err := CollectHermes(context.Background(), s, src)
		wantCommitted := 257
		if run > 0 {
			wantCommitted = 0
		}
		if err != nil || out.Status != "complete" || out.Observations != wantCommitted || summary(t, s).Observations != 257 {
			t.Fatalf("run %d: %+v %v", run, out, err)
		}
		rows, err := stored.Query(`SELECT id,role,timestamp_ms FROM observations WHERE source_id=? ORDER BY id`, mustHermesID(t, s, src))
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		var assistant, tool, later int
		for rows.Next() {
			var id, role string
			var ms int64
			if err := rows.Scan(&id, &role, &ms); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			if role == "assistant" && ms == 1795626000000 {
				assistant++
			}
			if role == "tool" && ms == 1795626000000 {
				tool++
			}
			if role == "assistant" && ms == 1795626001000 {
				later++
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		// The 254 filler messages have the assistant/base timestamp.
		if len(ids) != 257 || assistant != 255 || tool != 1 || later != 1 {
			t.Fatalf("run %d: count=%d assistant=%d tool=%d later=%d", run, len(ids), assistant, tool, later)
		}
		if run > 0 {
			for i := range ids {
				if ids[i] != prior[i] {
					t.Fatal("observation identity changed across identical scans")
				}
			}
		}
		prior = ids
	}
}
