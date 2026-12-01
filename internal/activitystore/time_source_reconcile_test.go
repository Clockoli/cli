//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"
)

func drainSourceTime(t *testing.T, s *Store) {
	t.Helper()
	for i := 0; i < 32; i++ {
		r, e := s.ReconcileTime(context.Background(), 1000, 2000, 256)
		if e != nil {
			t.Fatal(e)
		}
		if !r.Partial {
			return
		}
	}
	t.Fatal("time queue did not drain")
}

func TestSourceCollectionBeforeTimeImportAvoidsPerObservationQueue(t *testing.T) {
	s, _, source := fixture(t)
	b := batch(source)
	for i := 0; i < 24; i++ {
		b.Observations = append(b.Observations, Observation{ID: s.ScopedID("synthetic-observation", string(rune('a'+i))), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: int64(300 + i)})
	}
	if err := s.Apply(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if n := timeCount(t, s, "time_ranges"); n != 0 {
		t.Fatalf("source-only collection queued %d needless matching ranges", n)
	}
	if _, err := s.ImportTime(context.Background(), "repo", "human", "actor", []TimeEntryInput{timeInput("record", 100, 400)}, true); err != nil {
		t.Fatal(err)
	}
	if n := timeCount(t, s, "time_ranges"); n != 1 {
		t.Fatalf("later time import failed to enqueue existing evidence: %d", n)
	}
}

func TestSourceObservationOutsideTrackedIntervalsDoesNotQueue(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if _, err := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{timeInput("record", 100, 200)}, true); err != nil {
		t.Fatal(err)
	}
	drainSourceTime(t, s)
	b := batch(source)
	b.Observations[0].TimestampMS = 300
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	if n := timeCount(t, s, "time_ranges"); n != 0 {
		t.Fatalf("unrelated observation queued %d historical ranges", n)
	}
}

func TestSourceReplacementInvalidatesOnlyEvidenceAndRestoresKeyedDecision(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	a.Observations[0].TimestampMS = 101
	if e := s.Apply(ctx, a); e != nil {
		t.Fatal(e)
	}
	input := timeInput("source-task", 100, 200)
	if _, e := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{input}, true); e != nil {
		t.Fatal(e)
	}
	drainSourceTime(t, s)
	obs := a.Observations[0].ID
	var taskID string
	if e := s.db.QueryRow(`SELECT task_id FROM time_entries LIMIT 1`).Scan(&taskID); e != nil {
		t.Fatal(e)
	}
	if e := s.DecideTime(ctx, obs, taskID, "confirm"); e != nil {
		t.Fatal(e)
	}
	gone := batch(id)
	gone.Expected = &a.Source.CursorState
	gone.Source.Generation++
	gone.Replace = true
	gone.Observations = nil
	if e := s.Apply(ctx, gone); e != nil {
		t.Fatal(e)
	}
	for _, table := range []string{"time_candidates", "time_assignments"} {
		var n int
		if e := s.db.QueryRow(`SELECT count(*) FROM `+table+` WHERE obs_id=?`, obs).Scan(&n); e != nil || n != 0 {
			t.Fatalf("%s stale: %d %v", table, n, e)
		}
	}
	var n int
	if e := s.db.QueryRow(`SELECT count(*) FROM manual_decisions WHERE obs_id=?`, obs).Scan(&n); e != nil || n != 1 {
		t.Fatalf("decision lost: %d %v", n, e)
	}
	if e := s.db.QueryRow(`SELECT count(*) FROM usage_events WHERE source_id=?`, id).Scan(&n); e != nil || n != 1 {
		t.Fatalf("usage changed: %d %v", n, e)
	}
	reappeared := batch(id)
	reappeared.Expected = &gone.Source.CursorState
	reappeared.Source.Generation = 3
	reappeared.Replace = true
	if e := s.Apply(ctx, reappeared); e != nil {
		t.Fatal(e)
	}
	drainSourceTime(t, s)
	explanation, e := s.ExplainTime(ctx, obs)
	if e != nil || explanation.Status != "assigned" || explanation.TaskID != taskID {
		t.Fatalf("keyed decision not restored: %+v %v", explanation, e)
	}
}

func TestSourceReplacementRequeuesOldAndNewHistoricalStamps(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	if _, e := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{timeInput("record", 100, 400)}, true); e != nil {
		t.Fatal(e)
	}
	a := batch(id)
	if e := s.Apply(ctx, a); e != nil {
		t.Fatal(e)
	}
	drainSourceTime(t, s)
	next := batch(id)
	next.Expected = &a.Source.CursorState
	next.Source.Generation++
	next.Replace = true
	next.Observations[0].TimestampMS = 250
	if e := s.Apply(ctx, next); e != nil {
		t.Fatal(e)
	}
	var old, newStamp int
	if e := s.db.QueryRow(`SELECT count(*) FROM time_ranges WHERE start_ms=101 AND end_ms=102`).Scan(&old); e != nil {
		t.Fatal(e)
	}
	if e := s.db.QueryRow(`SELECT count(*) FROM time_ranges WHERE start_ms=250 AND end_ms=251`).Scan(&newStamp); e != nil {
		t.Fatal(e)
	}
	if old != 1 || newStamp != 1 {
		t.Fatalf("historical intervals: old=%d new=%d", old, newStamp)
	}
	drainSourceTime(t, s)
	x, e := s.ExplainTime(ctx, a.Observations[0].ID)
	if e != nil || x.TimestampMS != 250 || x.Status == "pending" {
		t.Fatalf("historical change unresolved: %+v %v", x, e)
	}
}

func TestPromoteStageSourceTimeAndQueueFailureRollback(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if e := s.Apply(ctx, a); e != nil {
		t.Fatal(e)
	}
	drainSourceTime(t, s)
	if _, e := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{timeInput("stage-old", 100, 200)}, true); e != nil {
		t.Fatal(e)
	}
	drainSourceTime(t, s)
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Observations[0].TimestampMS = 300
	if e := s.RestartStage(ctx, StageBatch{Base: base, Batch: next, EOF: true}); e != nil {
		t.Fatal(e)
	}
	stage, _, _ := s.Stage(ctx, id)
	if _, e := s.db.Exec(`CREATE TRIGGER reject_source_queue BEFORE INSERT ON time_ranges BEGIN SELECT RAISE(ABORT,'blocked'); END`); e != nil {
		t.Fatal(e)
	}
	if e := s.PromoteStage(ctx, stage); e == nil {
		t.Fatal("queue failure accepted")
	}
	var stamp int64
	if e := s.db.QueryRow(`SELECT timestamp_ms FROM observations WHERE id=?`, a.Observations[0].ID).Scan(&stamp); e != nil || stamp != 101 {
		t.Fatalf("publication not rolled back: %d %v", stamp, e)
	}
	if got, _, e := s.Stage(ctx, id); e != nil || got != stage {
		t.Fatalf("stage lost: %+v %v", got, e)
	}
	if _, e := s.db.Exec(`DROP TRIGGER reject_source_queue`); e != nil {
		t.Fatal(e)
	}
	if e := s.PromoteStage(ctx, stage); e != nil {
		t.Fatal(e)
	}
	if e := s.db.QueryRow(`SELECT timestamp_ms FROM observations WHERE id=?`, a.Observations[0].ID).Scan(&stamp); e != nil || stamp != 300 {
		t.Fatalf("publication missing: %d %v", stamp, e)
	}
	for _, table := range []string{"time_candidates", "time_assignments"} {
		var n int
		if e := s.db.QueryRow(`SELECT count(*) FROM `+table+` WHERE obs_id=?`, a.Observations[0].ID).Scan(&n); e != nil || n != 0 {
			t.Fatalf("staged derived evidence stale in %s: %d %v", table, n, e)
		}
	}
	drainSourceTime(t, s)
	x, e := s.ExplainTime(ctx, a.Observations[0].ID)
	if e != nil || x.Status == "pending" {
		t.Fatalf("staged history not matched: %+v %v", x, e)
	}
}

func TestSourceAppendHistoricalObservationAndQueueFailureRollback(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	if _, e := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{timeInput("record", 100, 300)}, true); e != nil {
		t.Fatal(e)
	}
	a := batch(id)
	if e := s.Apply(ctx, a); e != nil {
		t.Fatal(e)
	}
	drainSourceTime(t, s)
	added := batch(id)
	added.Expected = &a.Source.CursorState
	added.Observations[0].ID = s.ScopedID("observation", "late-historical")
	added.Observations[0].TimestampMS = 250
	if _, e := s.db.Exec(`CREATE TRIGGER reject_live_queue BEFORE INSERT ON time_ranges BEGIN SELECT RAISE(ABORT,'blocked'); END`); e != nil {
		t.Fatal(e)
	}
	if e := s.Apply(ctx, added); e == nil {
		t.Fatal("queue failure accepted")
	}
	var n int
	if e := s.db.QueryRow(`SELECT count(*) FROM observations WHERE id=?`, added.Observations[0].ID).Scan(&n); e != nil || n != 0 {
		t.Fatalf("failed append published: %d %v", n, e)
	}
	if _, e := s.db.Exec(`DROP TRIGGER reject_live_queue`); e != nil {
		t.Fatal(e)
	}
	if e := s.Apply(ctx, added); e != nil {
		t.Fatal(e)
	}
	if e := s.db.QueryRow(`SELECT count(*) FROM time_ranges WHERE start_ms=250 AND end_ms=251`).Scan(&n); e != nil || n != 1 {
		t.Fatalf("append not queued: %d %v", n, e)
	}
	drainSourceTime(t, s)
	x, e := s.ExplainTime(ctx, added.Observations[0].ID)
	if e != nil || x.Status == "pending" {
		t.Fatalf("append not reconciled: %+v %v", x, e)
	}
}
func TestSourceOrphanDecisionSurvivesAbsenceAndReappearance(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if e := s.Apply(ctx, a); e != nil {
		t.Fatal(e)
	}
	input := timeInput("orphan-task", 100, 200)
	if _, e := s.ImportTime(ctx, "repo-1", "human", "user-1", []TimeEntryInput{input}, true); e != nil {
		t.Fatal(e)
	}
	drainSourceTime(t, s)
	var task string
	if e := s.db.QueryRow(`SELECT task_id FROM time_entries LIMIT 1`).Scan(&task); e != nil {
		t.Fatal(e)
	}
	if e := s.DecideTime(ctx, a.Observations[0].ID, task, "reject"); e != nil {
		t.Fatal(e)
	}
	if _, e := s.ImportTime(ctx, "repo-1", "human", "user-1", nil, true); e != nil {
		t.Fatal(e)
	}
	missing := batch(id)
	missing.Expected = &a.Source.CursorState
	missing.Source.Generation++
	missing.Replace = true
	missing.Observations = nil
	if e := s.Apply(ctx, missing); e != nil {
		t.Fatal(e)
	}
	back := batch(id)
	back.Expected = &missing.Source.CursorState
	back.Source.Generation = 3
	back.Replace = true
	if e := s.Apply(ctx, back); e != nil {
		t.Fatal(e)
	}
	drainSourceTime(t, s)
	var n int
	if e := s.db.QueryRow(`SELECT count(*) FROM manual_decisions WHERE obs_id=? AND task_id=? AND action='reject'`, a.Observations[0].ID, task).Scan(&n); e != nil || n != 1 {
		t.Fatalf("orphan decision lost: %d %v", n, e)
	}
	if e := s.DecideTime(ctx, a.Observations[0].ID, task, "unreject"); e != nil {
		t.Fatalf("orphan veto not reversible: %v", e)
	}
}
