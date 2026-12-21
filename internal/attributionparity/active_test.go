package attributionparity

import (
	"database/sql"
	"regexp"
	"testing"
	"time"
)

func TestActiveScopeAndBoundaries(t *testing.T) {
	start := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	stamp := func(i int) string { return start.Add(time.Duration(i) * time.Minute).Format(time.RFC3339) }
	catalog := map[string]taskInfo{}
	tasks := map[string]any{}
	add := func(id, owner string, end int) {
		u := "https://github.com/" + owner + "/example/issues/" + id
		catalog[id] = taskInfo{URL: u, Intervals: []interval{{stamp(-1), stamp(end)}}}
		tasks[id] = map[string]any{"canonical_url": u, "title": "test title"}
	}
	add("1", "org", 1)
	add("2", "org", 2)
	add("3", "org", 0)
	rows := map[string]activity{}
	for i, text := range []string{"Implement search", "Run tests", "Excluded material", "Check output", "password=sensitive", "Check output"} {
		id := stamp(i)
		rows[id] = activity{Agent: "hermes", Logical: "one", UTC: id, Repository: sql.NullString{String: "example", Valid: true}, Chunks: `["` + text + `"]`}
	}
	check := func(blocked bool) {
		o := map[string]map[string]any{}
		c := map[string]continuationEvidence{}
		activeOffers(rows, o, tasks, c, catalog, start, start.Add(time.Hour), regexp.MustCompile("Excluded"))
		if blocked {
			if len(o) != 0 {
				t.Fatal("ambiguous basename")
			}
			return
		}
		if len(o) != 4 || len(o[stamp(1)]) != 2 || o[stamp(1)]["3"] != nil || len(c) != 1 || c[stamp(1)].previous == "" {
			t.Fatal(o, c)
		}
	}
	check(false)
	add("4", "other", 3)
	check(true)
}
