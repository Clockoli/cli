package activitycollect

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestHermesCopiedUIDCanonicalOwnerAcrossPagesAndReopen(t *testing.T) {
	s, db, src, storage := hermesFixture(t)
	for _, session := range []string{"first-private", "second-private"} {
		if _, err := db.Exec(`INSERT INTO sessions(id) VALUES(?)`, session); err != nil {
			t.Fatal(err)
		}
	}
	for id := 1; id <= 259; id++ {
		session, uid, role, stamp := "first-private", "", "assistant", int64(1795626000)
		if id == 1 {
			uid = "private-copied-uid"
		}
		if id >= 257 {
			session, uid = "second-private", "private-copied-uid"
		}
		if id == 258 {
			role = "tool"
		}
		if id == 259 {
			stamp++
		}
		if _, err := db.Exec(`INSERT INTO messages(id,session_id,role,timestamp,message_uid) VALUES(?,?,?,?,?)`, id, session, role, stamp, uid); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := sql.Open("sqlite", storage)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	check := func(want int, total int64) {
		t.Helper()
		out, err := CollectHermes(context.Background(), s, src)
		if err != nil || out.Status != "complete" || out.Observations != want || summary(t, s).Observations != total {
			t.Fatalf("collect: %+v %v %+v", out, err, summary(t, s))
		}
		canonical := s.ScopedID("observation", mustHermesID(t, s, src), "uid:private-copied-uid", "assistant", "1795626000000")
		first := s.ScopedID("session", "hermes", mustHermesID(t, s, src), "first-private")
		var owner string
		if err := stored.QueryRow(`SELECT session_id FROM observations WHERE id=?`, canonical).Scan(&owner); err != nil || owner != first {
			t.Fatalf("canonical owner: %q %v", owner, err)
		}
		var n int
		if err := stored.QueryRow(`SELECT count(*) FROM observations WHERE source_id=? AND role='assistant' AND timestamp_ms=1795626000000`, mustHermesID(t, s, src)).Scan(&n); err != nil || n != 256 {
			t.Fatalf("equivalent copies: %d %v", n, err)
		}
		raw, err := os.ReadFile(storage)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "private-copied-uid") {
			t.Fatal("raw UID persisted")
		}
	}
	check(258, 258)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: filepath.Join(filepath.Dir(storage), "config"), DBPath: storage})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check(0, 258)
	if _, err := db.Exec(`INSERT INTO messages(id,session_id,role,timestamp,message_uid) VALUES(260,'second-private','user',1795626000,'private-copied-uid')`); err != nil {
		t.Fatal(err)
	}
	check(259, 259)
	if _, err := db.Exec(`UPDATE messages SET role='assistant' WHERE id=258`); err != nil {
		t.Fatal(err)
	}
	check(258, 258)
	if _, err := db.Exec(`UPDATE messages SET timestamp=1795626000 WHERE id=259`); err != nil {
		t.Fatal(err)
	}
	check(257, 257)
}
