package activitycollect

import (
	"context"
	"database/sql"
	"testing"
)

func TestHermesCopiedUIDTwoSessionsOneObservation(t *testing.T) {
	s, db, src, storage := hermesFixture(t)
	for _, session := range []string{"one-private", "two-private"} {
		if _, err := db.Exec(`INSERT INTO sessions(id) VALUES(?)`, session); err != nil {
			t.Fatal(err)
		}
	}
	hermesInsert(t, db, 1, "one-private", "copied-private-uid")
	hermesInsert(t, db, 2, "two-private", "copied-private-uid")
	for run := 0; run < 2; run++ {
		out, err := CollectHermes(context.Background(), s, src)
		want := 1
		if run > 0 {
			want = 0
		}
		if err != nil || out.Observations != want || summary(t, s).Observations != 1 || summary(t, s).Sessions != 2 {
			t.Fatalf("run %d: %+v %v %+v", run, out, err, summary(t, s))
		}
		stored, err := sql.Open("sqlite", storage)
		if err != nil {
			t.Fatal(err)
		}
		var owner string
		err = stored.QueryRow(`SELECT session_id FROM observations WHERE source_id=?`, mustHermesID(t, s, src)).Scan(&owner)
		stored.Close()
		if err != nil || owner != s.ScopedID("session", "hermes", mustHermesID(t, s, src), "one-private") {
			t.Fatalf("owner %q %v", owner, err)
		}
	}
}
