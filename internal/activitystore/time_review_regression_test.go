//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestTimeCandidatesPagePastSharedTimestamp(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	b.Observations = make([]Observation, 1001)
	for i := range b.Observations {
		b.Observations[i] = Observation{ID: s.ScopedID("observation", fmt.Sprint(i)), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 125}
	}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	first, err := s.ListTimeDecisions(ctx, 100, 200, 1000, -1, "")
	if err != nil || len(first.Items) != 1000 || !first.HasMore || first.NextAfterMS != 125 || first.NextAfterID != first.Items[999].ObservationID {
		t.Fatalf("first page incomplete: size=%d more=%v err=%v", len(first.Items), first.HasMore, err)
	}
	second, err := s.ListTimeDecisions(ctx, 100, 200, 1000, first.NextAfterMS, first.NextAfterID)
	if err != nil || len(second.Items) != 1 || second.HasMore || second.Items[0].ObservationID == first.NextAfterID {
		t.Fatalf("shared timestamp skipped or repeated: %+v %v", second, err)
	}
	if _, err := s.ListTimeDecisions(ctx, 100, 200, 100, -1, first.NextAfterID); err == nil {
		t.Fatal("accepted incomplete cursor")
	}
}

func TestTimeMatcherRejectsUnboundedOverlappingTasks(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	b.Observations = []Observation{{ID: s.ScopedID("observation", "dense"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 125}}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO time_scopes(id,revision,last_import_complete) VALUES('dense-scope',1,1)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1001; i++ {
		if _, err = tx.Exec(`INSERT INTO time_entries(id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision) VALUES(?,'dense-scope',?,'repo',100,200,'rev',1)`, fmt.Sprintf("dense-record-%d", i), s.ScopedID("time-task", fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileTime(ctx, 100, 200, 1); err == nil {
		t.Fatal("accepted more overlapping tasks than bounded matching limit")
	}
	if timeCount(t, s, "time_candidates") != 0 || timeCount(t, s, "time_assignments") != 0 {
		t.Fatal("partial candidate publication after overflow")
	}
	if _, err = s.db.Exec(`DELETE FROM time_entries WHERE id='dense-record-1000'`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileTime(ctx, 100, 200, 1); err != nil {
		t.Fatalf("exactly 1000 candidates should fit: %v", err)
	}
	if got := timeCount(t, s, "time_candidates"); got != 1000 {
		t.Fatalf("lost bounded candidates: %d", got)
	}
	explanation, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(explanation.Candidates) != 1000 || explanation.Status != "ambiguous" {
		t.Fatalf("bounded explanation incomplete: %d %s %v", len(explanation.Candidates), explanation.Status, err)
	}
}

func TestTimeMatcherRejectsDenseRepeatedEntryScan(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	b.Observations = []Observation{{ID: s.ScopedID("observation", "repeated"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 125}}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO time_scopes(id,revision,last_import_complete) VALUES('repeated-scope',1,1)`); err != nil {
		t.Fatal(err)
	}
	task := s.ScopedID("time-task", "one")
	for i := 0; i < 5000; i++ {
		if _, err = tx.Exec(`INSERT INTO time_entries(id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision) VALUES(?,'repeated-scope',?,'repo',100,200,'rev',1)`, fmt.Sprintf("repeated-record-%d", i), task); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileTime(ctx, 100, 200, 1); err == nil {
		t.Fatal("dense entries bypassed the bounded scan despite one distinct task")
	}
	if timeCount(t, s, "time_candidates") != 0 || timeCount(t, s, "time_assignments") != 0 {
		t.Fatal("dense scan partially published candidates")
	}
}

func TestTimeMatcherFutureSideCompletesDensePast(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	b.Observations = []Observation{{ID: s.ScopedID("observation", "future-side"), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: 125}}
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO time_scopes(id,revision,last_import_complete) VALUES('past-scope',1,1)`); err != nil {
		t.Fatal(err)
	}
	task := s.ScopedID("time-task", "current")
	for i := 0; i < 5000; i++ {
		if _, err = tx.Exec(`INSERT INTO time_entries(id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision) VALUES(?,'past-scope',?,'repo',100,110,'rev',1)`, fmt.Sprintf("past-record-%d", i), task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(`INSERT INTO time_entries(id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision) VALUES('current','past-scope',?,'repo',100,200,'rev',1)`, task); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileTime(ctx, 100, 200, 1); err != nil {
		t.Fatalf("small future-side bound should be complete: %v", err)
	}
	if got := timeCount(t, s, "time_candidates"); got != 1 {
		t.Fatalf("future-side overlap lost: %d", got)
	}
}

func TestTimeMatcherBoundedQueriesUseIndexesWithoutSort(t *testing.T) {
	s, _, _ := fixture(t)
	for _, tc := range []struct{ query, index string }{
		{`SELECT task_id,start_ms,end_ms FROM time_entries INDEXED BY idx_time_entries_start WHERE start_ms<=? ORDER BY start_ms,id LIMIT 4097`, "idx_time_entries_start"},
		{`SELECT task_id,start_ms,end_ms FROM time_entries INDEXED BY idx_time_entries_end WHERE end_ms>? ORDER BY end_ms,start_ms,task_id LIMIT 4097`, "idx_time_entries_end"},
		{`SELECT 1 FROM time_entries WHERE task_id=? LIMIT 1`, "idx_time_entries_task"},
	} {
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+tc.query, 125)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for rows.Next() {
			var id, parent, ignored int
			var detail string
			if err = rows.Scan(&id, &parent, &ignored, &detail); err != nil {
				break
			}
			if strings.Contains(detail, "TEMP B-TREE") {
				t.Fatalf("bounded scan sorts whole range: %s", detail)
			}
			found = found || strings.Contains(detail, tc.index)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil || !found {
			t.Fatalf("bounded scan missing covering range index %s: %v", tc.index, err)
		}
	}
}
