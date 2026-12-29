package attributionsource

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestFrozenOfflineParity has no baked-in private paths or reference labels.
// It is opt-in and reads the frozen Python index only; no inference is performed.
func TestFrozenOfflineParity(t *testing.T) {
	names := []string{"CLOCKOLI_SOURCE_PARITY_MAP", "CLOCKOLI_SOURCE_PARITY_KEY", "CLOCKOLI_SOURCE_PARITY_STATE", "CLOCKOLI_SOURCE_PARITY_INDEX", "CLOCKOLI_SOURCE_PARITY_METRICS", "CLOCKOLI_SOURCE_PARITY_TITLES"}
	values := make([]string, len(names))
	for i, n := range names {
		values[i] = os.Getenv(n)
	}
	if values[0] == "" {
		t.Skip("set explicit frozen offline parity inputs")
	}
	for i, v := range values {
		if v == "" {
			t.Fatalf("missing %s", names[i])
		}
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "index.sqlite")
	title := filepath.Join(dir, "titles.sqlite")
	result, err := Build(context.Background(), Config{CutoffUTC: "2026-12-02T00:00:00Z", SourceMap: values[0], IdentityKey: values[1], HermesState: values[2], Output: out, TitlesOutput: title})
	if err != nil {
		t.Fatal(err)
	}
	metricsRaw, err := os.ReadFile(values[4])
	if err != nil {
		t.Fatal(err)
	}
	var metrics struct {
		Counts     map[string]int `json:"counts"`
		Redactions map[string]int `json:"redactions"`
	}
	if err = json.Unmarshal(metricsRaw, &metrics); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Counts, metrics.Counts) {
		t.Errorf("categorical count difference: %s", mapDiff(metrics.Counts, result.Counts))
	}
	if !reflect.DeepEqual(result.Redactions, metrics.Redactions) {
		t.Errorf("redaction count difference: %s", mapDiff(metrics.Redactions, result.Redactions))
	}
	reference, err := sql.Open("sqlite", "file:"+values[3]+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer reference.Close()
	built, err := sql.Open("sqlite", "file:"+out+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer built.Close()
	compareRows(t, reference, built, "sources", `select source_id,agent,started_utc,ended_utc,title,title_missing,repository,branch,lineage_id,parent_id,source_fingerprint from sources order by source_id`)
	compareRows(t, reference, built, "segments", `select segment_id,source_id,utc,origin,request,issue_refs,inherited_copy from segments order by segment_id`)
	compareRows(t, reference, built, "fulltext", `select rowid,title,request,source_id,segment_id from fulltext order by source_id,segment_id,title,request`)
	titleReference, err := sql.Open("sqlite", "file:"+values[5]+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer titleReference.Close()
	titleBuilt, err := sql.Open("sqlite", "file:"+title+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer titleBuilt.Close()
	compareRows(t, titleReference, titleBuilt, "title sources", `select source_id,agent,started_utc,ended_utc,title,title_missing,repository,branch,lineage_id,parent_id,source_fingerprint from sources order by source_id`)
	compareRows(t, titleReference, titleBuilt, "title segments", `select segment_id,source_id,utc,origin,request,issue_refs,inherited_copy from segments order by segment_id`)
	compareRows(t, titleReference, titleBuilt, "title fulltext", `select rowid,title,request,source_id,segment_id from fulltext order by source_id,segment_id,title,request`)
}
func mapDiff(want, got map[string]int) string {
	out := ""
	for k, v := range want {
		if got[k] != v {
			out += fmt.Sprintf("%s:%d/%d ", k, v, got[k])
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok {
			out += fmt.Sprintf("%s:absent/%d ", k, v)
		}
	}
	return out
}
func compareRows(t *testing.T, reference, built *sql.DB, label, query string) {
	t.Helper()
	a, err := reference.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := built.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	columns, err := a.Columns()
	if err != nil {
		t.Fatal(err)
	}
	count, difference := 0, 0
	fields := map[string]int{}
	for {
		an, bn := a.Next(), b.Next()
		if !an && !bn {
			break
		}
		count++
		if an != bn {
			difference++
			continue
		}
		aa := make([]any, len(columns))
		bb := make([]any, len(columns))
		ap := make([]any, len(columns))
		bp := make([]any, len(columns))
		for i := range aa {
			ap[i] = &aa[i]
			bp[i] = &bb[i]
		}
		if err = a.Scan(ap...); err != nil {
			t.Fatal(err)
		}
		if err = b.Scan(bp...); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(aa, bb) {
			difference++
			for i := range aa {
				if !reflect.DeepEqual(aa[i], bb[i]) {
					fields[columns[i]]++

				}
			}
		}
	}
	if err = a.Err(); err != nil {
		t.Fatal(err)
	}
	if err = b.Err(); err != nil {
		t.Fatal(err)
	}
	if difference != 0 {
		t.Errorf("%s: %d mismatches across %d ordered rows; fields %v (private contents withheld)", label, difference, count, fields)
	} else {
		t.Logf("%s: %d rows match", label, count)
	}
}
