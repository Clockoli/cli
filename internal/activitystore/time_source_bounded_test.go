//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"fmt"
	"testing"
)

func TestSourceDenseDisjointIntervalsQueueConservatively(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO time_scopes(id,revision,last_import_complete) VALUES('dense-source-scope',1,1)`); err != nil {
		t.Fatal(err)
	}
	task := s.ScopedID("time-task", "dense-source")
	for i := 0; i < 5000; i++ {
		for _, interval := range []struct {
			prefix     string
			start, end int64
		}{{"past", 100, 110}, {"future", 140, 150}} {
			if _, err = tx.Exec(`INSERT INTO time_entries(id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision) VALUES(?,'dense-source-scope',?,?,?,?, 'rev',1)`, fmt.Sprintf("%s-%d", interval.prefix, i), task, "repo", interval.start, interval.end); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	b := batch(source)
	b.Observations[0].TimestampMS = 125
	if err = s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	if n := timeCount(t, s, "time_ranges"); n != 1 {
		t.Fatalf("unproven disjointness silently discarded retrospective work: %d", n)
	}
}

func TestSourceFutureOnlyIntervalsDoNotQueueEarlierObservations(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO time_scopes(id,revision,last_import_complete) VALUES('future-scope',1,1)`); err != nil {
		t.Fatal(err)
	}
	task := s.ScopedID("time-task", "future")
	for i := 0; i < 10000; i++ {
		if _, err = tx.Exec(`INSERT INTO time_entries(id,scope_id,task_id,repo_id,start_ms,end_ms,source_revision,seen_revision) VALUES(?,'future-scope',?,'repo',2000,3000,'rev',1)`, fmt.Sprintf("future-%d", i), task); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	b := batch(source)
	b.Observations = make([]Observation, 1000)
	for i := range b.Observations {
		b.Observations[i] = Observation{ID: s.ScopedID("observation", fmt.Sprint(i)), SessionID: b.Sessions[0].ID, Kind: "message", TimestampMS: int64(125 + i)}
	}
	if err = s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	if n := timeCount(t, s, "time_ranges"); n != 0 {
		t.Fatalf("future-only intervals queued unrelated observations: %d", n)
	}
}
