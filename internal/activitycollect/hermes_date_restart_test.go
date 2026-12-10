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
	before := summary(t, reopened)
	if out, err := window(reopened); err != nil || out.Status != "partial" || out.ErrorCode != "budget" || summary(t, reopened).Observations != before.Observations {
		t.Fatalf("bounded replay: %+v %v", out, err)
	}
}
