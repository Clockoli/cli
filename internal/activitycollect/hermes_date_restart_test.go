package activitycollect

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestCollectHermesDateRangeRestartReplayAndBoundedFallback(t *testing.T) {
	store, db, source, storage := hermesFixture(t)
	for _, q := range []string{
		"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"INSERT INTO sessions(id,started_at,last_activity_at) VALUES('stale',100,100)",
		"INSERT INTO messages(id,session_id,role,timestamp,content) VALUES(1,'stale','user',201,'request')",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	window := func(s *activitystore.Store) (Outcome, error) {
		return CollectHermesDateRange(ctx, s, source, time.Unix(200, 0), time.Unix(210, 0))
	}
	if out, err := window(store); err != nil || out.Status != "complete" {
		t.Fatalf("initial: %+v %v", out, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := activitystore.OpenExistingWritable(ctx, activitystore.Options{ConfigDir: filepath.Join(filepath.Dir(storage), "config"), DBPath: storage})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if out, err := window(reopened); err != nil || out.Status != "complete" || summary(t, reopened).Observations != 2 {
		t.Fatalf("restart replay: %+v %v", out, err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 788; i++ {
		if _, err := tx.Exec("INSERT INTO sessions(id,started_at,last_activity_at) VALUES(?,?,?)", fmt.Sprintf("old%03d", i), 100, 100); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if out, err := window(reopened); err != nil || out.Status != "complete" || summary(t, reopened).Observations != 2 {
		t.Fatalf("large stale metadata fallback: %+v %v", out, err)
	}
	tx, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 8194; i++ {
		if _, err := tx.Exec("INSERT INTO messages(id,session_id,role,timestamp) VALUES(?,'stale','user',201)", i); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if out, err := window(reopened); err != nil || out.Status != "complete" || summary(t, reopened).Observations != 8195 {
		t.Fatalf("bounded replay: %+v %v", out, err)
	}
}

func TestHermesWindowInterruptedPageAndIrrelevantPayload(t *testing.T) {
	for _, edited := range []bool{false, true} {
		t.Run(fmt.Sprint(edited), func(t *testing.T) {
			store, db, source, _ := hermesFixture(t)
			for _, q := range []string{
				"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
				"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
				"INSERT INTO sessions(id,started_at,last_activity_at,input_tokens) VALUES('active',100,202,500)",
				"WITH RECURSIVE v(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM v WHERE i<200) INSERT INTO messages(id,session_id,role,timestamp,content) SELECT i,'active','tool',201,CASE WHEN i=12 THEN zeroblob(2000000) END FROM v",
				"INSERT INTO messages(id,session_id,role,timestamp,content) VALUES(201,'active','',202,'request')",
			} {
				if _, e := db.Exec(q); e != nil {
					t.Fatal(e)
				}
			}
			ctx := context.Background()
			id, _ := store.SourceID("hermes", "sqlite", source.Path)
			collect := func() (Outcome, error) {
				return CollectHermesDateRange(ctx, store, source, time.Unix(200, 0), time.Unix(210, 0))
			}
			if _, e := collect(); e == nil {
				t.Fatal("expected invalid metadata")
			}
			st, ok, e := store.Stage(ctx, id)
			if e != nil || !ok || st.Cursor.Offset != 200 || summary(t, store).Observations != 0 {
				t.Fatal("uncommitted page leaked or was not persisted")
			}
			if edited {
				if _, e := db.Exec("DELETE FROM messages WHERE id=1"); e != nil {
					t.Fatal(e)
				}
			}
			if _, e := db.Exec("UPDATE messages SET role='user' WHERE id=201"); e != nil {
				t.Fatal(e)
			}
			want := 202
			if edited {
				want--
			}
			out, e := collect()
			if e != nil || out.Status != "complete" || int(out.Observations) != want || out.UsageEvents != 1 {
				t.Fatalf("resume %+v %v", out, e)
			}
			if _, ok, e := store.Stage(ctx, id); e != nil || ok {
				t.Fatal("stage not cleared")
			}
			if _, e := db.Exec("DELETE FROM messages WHERE id=201"); e != nil {
				t.Fatal(e)
			}
			if out, e = collect(); e != nil || int(out.Observations) != want-1 || int(summary(t, store).Observations) != want-1 {
				t.Fatalf("deleted in-range user message retained: %+v %v", out, e)
			}
		})
	}
}
