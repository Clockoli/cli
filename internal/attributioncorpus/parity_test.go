package attributioncorpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Opt-in, read-only frozen comparison. Neither row content nor source paths
// escape the process or the private temp directory.
func TestFrozenCorpusParity(t *testing.T) {
	if os.Getenv("CLOCKOLI_CORPUS_PARITY") != "1" {
		t.Skip("private offline inputs not requested")
	}
	home, e := os.UserHomeDir()
	if e != nil {
		t.Fatal(e)
	}
	scratch := filepath.Join(home, ".hermes", "cache", "scratch")
	base := filepath.Join(scratch, "clockoli-gold-standard-v2")
	c := Config{CutoffUTC: "2026-12-02T00:00:00Z",
		SourceIndex: filepath.Join(scratch, "clockoli-retrieval-benchmark", "index.sqlite"),
		Inventory:   filepath.Join(scratch, "clockoli-gold-standard", "investigator-a", "source-map.json"),
		HermesState: filepath.Join(home, ".hermes", "state.db"),
		IdentityKey: filepath.Join(scratch, "clockoli-gold-standard", "reference", "identity.key"),
		AliasKey:    filepath.Join(base, "benchmark-prep", "alias-key.bin"),
		Output:      filepath.Join(t.TempDir(), "segments.sqlite"),
	}
	pinHistoricalSources(t, &c)
	result, e := Build(context.Background(), c)
	if e != nil {
		t.Fatalf("corpus build: %v", e)
	}
	frozenPath := filepath.Join(base, "corrected-pipeline-v4", "segments.sqlite")
	got, e := openReadOnly(c.Output, true)
	if e != nil {
		t.Fatal(e)
	}
	defer got.Close()
	want, e := openReadOnly(frozenPath, true)
	if e != nil {
		t.Fatal(e)
	}
	defer want.Close()
	var n int
	if e = want.QueryRow("select count(*) from segments").Scan(&n); e != nil {
		t.Fatal(e)
	}
	t.Logf("categorical counts: %v", result.Counts)
	if result.Counts["included"] != n {
		t.Errorf("included count: got %d want %d", result.Counts["included"], n)
	}
	fields := "event_alias,source_id,logical_alias,utc,agent,repository,branch,native_length,index_length,redacted_length,chunks_json,typed_refs_json,redactions_json,partial,prior_events_json"
	compareRows := func(db *sql.DB, query string) ([][]any, error) {
		rows, e := db.Query(query)
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		columns, e := rows.Columns()
		if e != nil {
			return nil, e
		}
		out := [][]any{}
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if e = rows.Scan(pointers...); e != nil {
				return nil, e
			}
			for i, v := range values {
				if b, ok := v.([]byte); ok {
					values[i] = string(b)
				}
				if i < len(columns) && columns[i] != "event_alias" && columns[i] != "source_id" && columns[i] != "logical_alias" && columns[i] != "utc" && columns[i] != "agent" && columns[i] != "repository" && columns[i] != "branch" && columns[i] != "text" {
					if s, ok := values[i].(string); ok && len(s) > 0 && (s[0] == '[' || s[0] == '{') {
						var x any
						if json.Unmarshal([]byte(s), &x) == nil {
							values[i] = x
						}
					}
				}
			}
			out = append(out, values)
		}
		return out, rows.Err()
	}
	for _, item := range []struct{ name, query string }{{"segments", "select " + fields + " from segments order by event_alias"}, {"fts", "select event_alias,text from fts order by event_alias,text"}} {
		a, e := compareRows(got, item.query)
		if e != nil {
			t.Fatal(e)
		}
		b, e := compareRows(want, item.query)
		if e != nil {
			t.Fatal(e)
		}
		if len(a) != len(b) {
			t.Errorf("%s count: got %d want %d", item.name, len(a), len(b))
		}
		mismatches := 0
		byColumn := map[int]int{}
		missing, extra := 0, 0
		if item.name == "segments" {
			from := map[string][]any{}
			to := map[string][]any{}
			for _, row := range a {
				from[row[0].(string)] = row
			}
			for _, row := range b {
				to[row[0].(string)] = row
			}
			for id, row := range from {
				other, ok := to[id]
				if !ok {
					extra++
					continue
				}
				for j := range row {
					if !reflect.DeepEqual(row[j], other[j]) {
						mismatches++
						byColumn[j]++
						if j == 10 {
							t.Logf("chunk mismatch shape: agent=%v chunks=%d/%d lengths=%v/%v partial=%v/%v", row[4], len(row[10].([]any)), len(other[10].([]any)), row[9], other[9], row[13], other[13])
						}
						if j == 12 {
							t.Logf("redaction counters got=%v want=%v", row[12], other[12])
						}
					}
				}
			}
			for id := range to {
				if _, ok := from[id]; !ok {
					missing++
				}
			}
		} else {
			from := map[string]int{}
			to := map[string]int{}
			for _, row := range a {
				from[row[0].(string)+"\x00"+row[1].(string)]++
			}
			for _, row := range b {
				to[row[0].(string)+"\x00"+row[1].(string)]++
			}
			for key, n := range from {
				if n > to[key] {
					extra += n - to[key]
				}
			}
			for key, n := range to {
				if n > from[key] {
					missing += n - from[key]
				}
			}
		}
		if mismatches > 0 || missing > 0 || extra > 0 {
			t.Errorf("%s missing=%d extra=%d row-field mismatches=%d by_column=%v (private values withheld)", item.name, missing, extra, mismatches, byColumn)
		}
	}
}
