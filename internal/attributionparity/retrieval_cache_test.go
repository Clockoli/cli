package attributionparity

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// The digests are captured from the original comparator-and-scoring algorithm.
// Only the two runtime measurements are excluded; all other retrieval fields,
// including ordered offers and ranked candidates, remain in the comparison.
func syntheticRetrieval(t testing.TB) (Inputs, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "activity.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`create table activities(activity_alias text primary key,event_alias text,agent text,logical_alias text,utc text,native_status text,native_turn_alias text,title text,repository text,branch text,chunks_json text,typed_refs_json text,prior_events_json text,partial integer)`,
		`create virtual table activity_fts using fts5(activity_alias unindexed,text)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 420 {
		alias := fmt.Sprintf("A%03d", i)
		stamp := []string{"2026-11-19T00:00:00Z", "2026-11-20T00:00:00Z", "2026-11-21T00:00:00Z", "2026-11-25T00:00:00Z", "2026-12-01T00:00:00Z", "2029-01-01T00:00:00Z"}[i%6]
		refs := `[]`
		if i%79 == 0 {
			refs = `["https://example.org/repo/issues/1"]`
		}
		if _, err := tx.Exec(`insert into activities values(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, alias, alias, "codex", alias, stamp, "completed", nil, "Synthetic alpha", "repo", "feature-1", `["alpha beta"]`, refs, `[]`, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`insert into activity_fts values(?,?)`, alias, "alpha beta"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "manifest.json")
	graph := filepath.Join(dir, "graph.json")
	tasks := map[string]taskInfo{
		"T1": {URL: "https://example.org/repo/issues/1", Titles: []string{"Synthetic alpha"}, Intervals: []interval{{"2026-11-20T00:00:00Z", "2026-11-20T00:00:00Z"}, {"2026-11-19T00:00:00Z", "2026-11-21T00:00:00Z"}, {"2026-11-20T00:00:00Z", "2026-11-25T00:00:00Z"}}},
		"T2": {URL: "https://example.org/repo/issues/2", Titles: []string{"Synthetic beta"}, Intervals: []interval{{"2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z"}, {"2026-11-21T00:00:00Z", "2026-11-25T00:00:00Z"}}},
		"T3": {URL: "https://example.org/repo/issues/3", Titles: []string{"Synthetic gamma"}, Intervals: []interval{{"2027-01-01T00:00:00Z", "2027-01-01T00:00:00Z"}}},
	}
	data, err := json.Marshal(map[string]any{"tasks": tasks})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(graph, []byte(`{"nodes":[],"edges":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	return Inputs{ActivityDB: path, Manifest: manifest, Graph: graph, CohortStartUTC: "2026-11-17T00:00:00Z", CutoffUTC: "2030-01-01T00:00:00Z"}, db
}

func TestSyntheticRetrievalBaselineJSON(t *testing.T) {
	in, db := syntheticRetrieval(t)
	defer db.Close()
	got, err := retrieve(db, in)
	if err != nil {
		t.Fatal(err)
	}
	delete(got, "build_seconds")
	delete(got, "peak_rss_bytes")
	data, err := marshalPythonJSON(got)
	if err != nil {
		t.Fatal(err)
	}
	const baseline = "6604525e6f9bc9722e4f93af143369b83ea9027e427b946c7ffaa96b8d212353"
	if digest := fmt.Sprintf("%x", sha256.Sum256(data)); digest != baseline {
		t.Fatalf("complete retrieval JSON differs from baseline algorithm: %s", digest)
	}
	expected := map[string]string{
		"T1": "af6be5fa1fcd29e85f90a1ffdc760da518b45f9e3cda7fed343f4f1f7517aeeb",
		"T2": "df31e53c2b2e8bb7ab8f957a503386841ad38a004648f402647becc191d85bb9",
		"T3": "78c9806082e3244794f48110b803df6abe67d4bf496dbffa79da498051d82b3b",
	}
	for _, task := range []string{"T1", "T2", "T3"} {
		entry := got["tasks"].(map[string]any)[task].(map[string]any)
		ranked := entry["ranked_all"].([]map[string]any)
		order := make([]any, 0, len(ranked))
		for _, item := range ranked {
			order = append(order, []any{item["activity_alias"], item["rank"]})
		}
		projection, err := marshalPythonJSON(map[string]any{"offers": entry["offers"], "ranks": order})
		if err != nil {
			t.Fatal(err)
		}
		if digest := fmt.Sprintf("%x", sha256.Sum256(projection)); digest != expected[task] {
			t.Errorf("%s ordered offers/ranks differ from baseline: %s", task, digest)
		}
	}
}

func TestCachedTemporalOrderMatchesBaseline(t *testing.T) {
	in, db := syntheticRetrieval(t)
	defer db.Close()
	items, err := readActivities(db, true, in.CohortStartUTC, in.CutoffUTC)
	if err != nil {
		t.Fatal(err)
	}
	for _, ivs := range [][]interval{
		{{"2026-11-20T00:00:00Z", "2026-11-20T00:00:00Z"}, {"2026-11-19T00:00:00Z", "2026-11-21T00:00:00Z"}, {"2026-11-20T00:00:00Z", "2026-11-25T00:00:00Z"}},
		{{"2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z"}},
		{{"2027-01-01T00:00:00Z", "2027-01-01T00:00:00Z"}},
	} {
		want := sortedKeys(items)
		got := sortedKeys(items)
		sortTemporalBaseline(want, items, ivs)
		distances := sortTemporalAliases(got, items, ivs)
		if !reflect.DeepEqual(got, want) {
			t.Fatal("cached temporal ordering differs from baseline")
		}
		for _, a := range got {
			if distances[a] != distanceHours(items[a].UTC, ivs) {
				t.Fatalf("cached distance differs for %s", a)
			}
		}
	}
}

func BenchmarkSyntheticTemporalComparator(b *testing.B) {
	in, db := syntheticRetrieval(b)
	defer db.Close()
	items, err := readActivities(db, true, in.CohortStartUTC, in.CutoffUTC)
	if err != nil {
		b.Fatal(err)
	}
	ivs := []interval{{"2026-11-20T00:00:00Z", "2026-11-20T00:00:00Z"}, {"2026-11-19T00:00:00Z", "2026-11-21T00:00:00Z"}, {"2026-11-20T00:00:00Z", "2026-11-25T00:00:00Z"}}
	for _, tc := range []struct {
		name string
		sort func([]string, map[string]activity, []interval)
	}{
		{"baseline", sortTemporalBaseline},
		{"cached", func(aliases []string, items map[string]activity, ivs []interval) {
			sortTemporalAliases(aliases, items, ivs)
		}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ResetTimer()
			for range b.N {
				aliases := sortedKeys(items)
				tc.sort(aliases, items, ivs)
			}
		})
	}
}

func sortTemporalBaseline(aliases []string, items map[string]activity, ivs []interval) {
	sort.Slice(aliases, func(i, j int) bool {
		x, y := items[aliases[i]], items[aliases[j]]
		dx, dy := distanceHours(x.UTC, ivs), distanceHours(y.UTC, ivs)
		if dx != dy {
			return dx < dy
		}
		if x.UTC != y.UTC {
			return x.UTC < y.UTC
		}
		return aliases[i] < aliases[j]
	})
}
