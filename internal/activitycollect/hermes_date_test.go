package activitycollect

import (
	"context"
	"testing"
	"time"
)

func TestCollectHermesDateRangeDefersStaleSessionWithoutPublishing(t *testing.T) {
	store, db, source, _ := hermesFixture(t)
	for _, q := range []string{
		"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"INSERT INTO sessions(id,started_at,last_activity_at) VALUES('active',200,201),('stale',100,100)",
		"INSERT INTO messages(id,session_id,role,timestamp,content) VALUES(1,'active','user',201,'request'),(2,'stale','user',202,'late request')",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	result, err := CollectHermesDateRange(context.Background(), store, source, time.Unix(200, 0), time.Unix(210, 0))
	if err != nil || result.Status != "complete" || result.Observations != 4 || result.UsageEvents != 0 {
		t.Fatalf("stale-session fallback failed: %+v %v", result, err)
	}
	if got := summary(t, store); got.Sources != 1 || got.Observations != 4 {
		t.Fatalf("stale evidence missing: %+v", got)
	}
}

func TestCollectHermesDateRangePastOldBudget(t *testing.T) {
	store, db, source, _ := hermesFixture(t)
	for _, q := range []string{
		"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("INSERT INTO sessions(id,started_at,last_activity_at) VALUES('stale',100,100)"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 8193; i++ {
		if _, err := tx.Exec("INSERT INTO messages(id,session_id,role,timestamp) VALUES(?,'stale','user',201)", i); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	result, err := CollectHermesDateRange(context.Background(), store, source, time.Unix(200, 0), time.Unix(210, 0))
	if err != nil || result.Status != "complete" || result.Observations != 8194 || summary(t, store).Sources != 1 {
		t.Fatalf("window must drain past multiple batches: %+v %v", result, err)
	}
}

func TestCollectHermesDateRangePublishesAndReplaysSelectedHistory(t *testing.T) {
	store, db, source, _ := hermesFixture(t)
	for _, q := range []string{
		"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"INSERT INTO sessions(id,started_at,last_activity_at) VALUES('older',100,100),('recent',200,202)",
		"INSERT INTO messages(id,session_id,role,timestamp,content) VALUES(1,'older','user',101,'old'),(2,'recent','user',201,'new')",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	id, err := store.SourceID("hermes", "sqlite", source.Path)
	if err != nil {
		t.Fatal(err)
	}
	var firstFingerprint string
	var firstGeneration int64
	for i := 0; i < 3; i++ {
		result, err := CollectHermesDateRange(ctx, store, source, time.Unix(200, 0), time.Unix(210, 0))
		if err != nil || result.Status != "complete" || summary(t, store).Observations != 2 {
			t.Fatalf("recent collection %d: %+v %v", i, result, err)
		}
		cursor, ok, err := store.Cursor(ctx, id)
		if err != nil || !ok {
			t.Fatalf("cursor %d: %v", i, err)
		}
		if i == 0 {
			firstFingerprint, firstGeneration = cursor.Fingerprint, cursor.Generation
		} else if cursor.Generation != firstGeneration || cursor.Fingerprint != firstFingerprint {
			t.Fatal("unchanged Hermes replay rewrote the published generation")
		}
	}
	if _, err := db.Exec("UPDATE messages SET content='edited' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	result, err := CollectHermesDateRange(ctx, store, source, time.Unix(200, 0), time.Unix(210, 0))
	if err != nil || result.Status != "complete" || summary(t, store).Observations != 2 {
		t.Fatalf("edited replay: %+v %v", result, err)
	}
	cursor, ok, err := store.Cursor(ctx, id)
	if err != nil || !ok || cursor.Generation <= firstGeneration || cursor.Fingerprint == firstFingerprint {
		t.Fatalf("edited message did not invalidate Hermes evidence: ok=%t err=%v", ok, err)
	}
}

func TestCollectHermesDateRangeKeepsUnrelatedPublishedHistory(t *testing.T) {
	store, db, source, _ := hermesFixture(t)
	for _, q := range []string{
		"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
		"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
		"INSERT INTO sessions(id,started_at,last_activity_at) VALUES('older',100,100),('recent',200,202)",
		"INSERT INTO messages(id,session_id,role,timestamp,content) VALUES(1,'older','user',101,'old'),(2,'recent','user',201,'new')",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if out, err := CollectHermes(ctx, store, source); err != nil || out.Status != "complete" || summary(t, store).Observations != 4 {
		t.Fatalf("seed: %+v %v", out, err)
	}
	if _, err := db.Exec("DELETE FROM messages WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	out, err := CollectHermesDateRange(ctx, store, source, time.Unix(200, 0), time.Unix(210, 0))
	if err != nil || out.Status != "complete" || summary(t, store).Observations != 3 {
		t.Fatalf("preserved history: %+v %v", out, err)
	}
	if _, err := db.Exec("DELETE FROM sessions WHERE id='recent'"); err != nil {
		t.Fatal(err)
	}
	out, err = CollectHermesDateRange(ctx, store, source, time.Unix(200, 0), time.Unix(210, 0))
	if err != nil || out.Status != "complete" || summary(t, store).Observations != 2 {
		t.Fatalf("deleted in-window session: %+v %v", out, err)
	}
}
