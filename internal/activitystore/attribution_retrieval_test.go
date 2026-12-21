//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

func TestRankedPrivateRetrievalBudgetAndExactException(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, source)
	items := make([]IndexedActivity, 0, 205)
	for i := 0; i < 205; i++ {
		text := "target " + strings.Repeat("filler ", 15)
		if i == 204 {
			text = "target target target"
		}
		items = append(items, IndexedActivity{ID: s.ScopedID("ranked-activity", string(rune(0x1000+i))), Text: text})
	}
	if err := s.ReplaceIndexedActivities(ctx, source, cursor, items); err != nil {
		t.Fatal(err)
	}
	hits, truncated, err := s.SearchRankedActivities(ctx, "target", 200, []string{items[0].ID})
	if err != nil || !truncated || len(hits) != 201 {
		t.Fatalf("ranked hits=%d truncated=%v err=%v", len(hits), truncated, err)
	}
	if hits[0].ID != items[0].ID || !hits[0].Exact {
		t.Fatalf("exact missing: %+v", hits[0])
	}
	if hits[1].ID != items[204].ID || hits[1].Rank != 1 {
		t.Fatalf("bm25 did not lead: %+v", hits[1])
	}
	for _, hit := range hits {
		if hit.Text != "" {
			t.Fatal("source text returned")
		}
	}
	zero, cut, err := s.SearchRankedActivities(ctx, "target", 0, []string{items[0].ID})
	if err != nil || !cut || len(zero) != 1 || !zero[0].Exact {
		t.Fatalf("zero budget exact exception: %+v %v %v", zero, cut, err)
	}
	empty, cut, err := s.SearchRankedActivities(ctx, `target" OR *`, 0, []string{items[0].ID})
	if err != nil || cut || len(empty) != 1 || !empty[0].Exact {
		t.Fatalf("escaped query: %+v %v %v", empty, cut, err)
	}
	if _, _, err := s.SearchRankedActivities(ctx, "target", 201, nil); err == nil {
		t.Fatal("unbounded retrieval accepted")
	}
	legacy, err := s.SearchActivities(ctx, "target", 100)
	if err != nil || len(legacy) != 100 {
		t.Fatalf("legacy limit changed: %d %v", len(legacy), err)
	}
}

func TestRankedTasksAndExactOutsideLexicalBudget(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	a := s.ScopedID("ranked-task", "a")
	b := s.ScopedID("ranked-task", "b")
	c := s.ScopedID("ranked-task", "c")
	for _, v := range []AttributionTask{{ID: a, Text: "signal filler filler filler"}, {ID: b, Text: "signal signal signal"}, {ID: c, Text: "signal filler filler"}} {
		if _, err := s.UpsertAttributionTask(ctx, v, 0); err != nil {
			t.Fatal(err)
		}
	}
	hits, truncated, err := s.SearchRankedAttributionTasks(ctx, "signal", 1, []string{a})
	if err != nil || !truncated || len(hits) != 2 || hits[0].ID != a || !hits[0].Exact || hits[1].ID != b || hits[1].Rank != 1 {
		t.Fatalf("ranked tasks: %+v %v %v", hits, truncated, err)
	}
	if hits[0].Text != "" || hits[1].Text != "" {
		t.Fatal("private text returned")
	}
}

func TestRankedTaskEligibilityAppliedBeforeGlobalFTSLimit(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	all := make([]string, 0, 121)
	for i := 0; i < 121; i++ {
		id := s.ScopedID("scoped-task", strconv.Itoa(i))
		if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: id, Text: "cache background"}, 0); err != nil {
			t.Fatal(err)
		}
		all = append(all, id)
	}
	global, truncated, err := s.SearchRankedAttributionTasks(ctx, "cache", 100, nil)
	if err != nil || !truncated || len(global) != 100 {
		t.Fatalf("global fixture: hits=%d truncated=%v err=%v", len(global), truncated, err)
	}
	seen := make(map[string]bool, len(global))
	for _, hit := range global {
		seen[hit.ID] = true
	}
	var eligible string
	for _, id := range all {
		if !seen[id] {
			eligible = id
			break
		}
	}
	if eligible == "" {
		t.Fatal("no task beyond global cap")
	}
	hits, truncated, err := s.SearchRankedAttributionTasksEligible(ctx, "cache", 2, []string{eligible})
	if err != nil || truncated || len(hits) != 1 || hits[0].ID != eligible || hits[0].Rank != 1 {
		t.Fatalf("eligible task omitted: hits=%d truncated=%v err=%v", len(hits), truncated, err)
	}
	if _, _, err := s.SearchRankedAttributionTasksEligible(ctx, "cache", 2, []string{eligible, eligible}); err == nil {
		t.Fatal("duplicate eligible IDs accepted")
	}
}
