//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"
)

func TestUnchangedAttributionIndexKeepsFTSRows(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	item := IndexedActivity{ID: s.ScopedID("index", "incremental"), Text: "synthetic alpha"}
	if err := s.ReplaceIndexedActivities(ctx, source, cursor, []IndexedActivity{item}); err != nil {
		t.Fatal(err)
	}
	var before, after int64
	if err := s.db.QueryRowContext(ctx, `SELECT rowid FROM attribution_activities WHERE id=?`, item.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	var writesBefore, writesAfter int64
	if err := s.db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&writesBefore); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceIndexedActivities(ctx, source, cursor, []IndexedActivity{item}); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&writesAfter); err != nil {
		t.Fatal(err)
	}
	if writesAfter != writesBefore {
		t.Fatal("unchanged source needlessly rewrote the FTS index")
	}
	if err := s.db.QueryRowContext(ctx, `SELECT rowid FROM attribution_activities WHERE id=?`, item.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatal("unchanged source needlessly rebuilt FTS rows")
	}
	item.Text = "synthetic beta"
	if err := s.ReplaceIndexedActivities(ctx, source, cursor, []IndexedActivity{item}); err != nil {
		t.Fatal(err)
	}
	matches, err := s.SearchActivities(ctx, "beta", 10)
	if err != nil || len(matches) != 1 {
		t.Fatal("changed terms not indexed")
	}
}

func TestAttributionRevisionLookupBeyondDefaultListLimit(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	for i := 0; i < 101; i++ {
		id := s.ScopedID("synthetic-task", string(rune(1000+i)))
		if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: id, Text: "synthetic task"}, 0); err != nil {
			t.Fatal(err)
		}
		if i == 100 {
			revision, found, err := s.AttributionTaskRevision(ctx, id)
			if err != nil || !found || revision != 1 {
				t.Fatal("bounded list hid a live task revision")
			}
		}
	}
}
