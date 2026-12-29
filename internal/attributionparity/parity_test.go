package attributionparity

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

func compareJSON(path string, a, b any, differences *[]string) {
	if len(*differences) > 30 {
		return
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			*differences = append(*differences, path+":type")
			return
		}
		for k, v := range x {
			compareJSON(path+"/"+k, v, y[k], differences)
		}
		for k := range y {
			if _, ok := x[k]; !ok {
				*differences = append(*differences, path+"/"+k+":missing")
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok {
			*differences = append(*differences, path+":type")
			return
		}
		if len(x) != len(y) {
			*differences = append(*differences, fmt.Sprintf("%s:len %d != %d", path, len(x), len(y)))
		}
		for i := 0; i < len(x) && i < len(y) && len(*differences) <= 30; i++ {
			compareJSON(fmt.Sprintf("%s/%d", path, i), x[i], y[i], differences)
		}
	default:
		if !reflect.DeepEqual(a, b) {
			*differences = append(*differences, fmt.Sprintf("%s:%T differs", path, a))
		}
	}
}

func TestSyntheticRetrievalAndPreflight(t *testing.T) {
	dir := t.TempDir()
	dbpath := filepath.Join(dir, "activity.sqlite")
	db, e := sql.Open("sqlite", dbpath)
	if e != nil {
		t.Fatal(e)
	}
	statements := []string{
		`create table activities(activity_alias text primary key,event_alias text,agent text,logical_alias text,utc text,native_status text,native_turn_alias text,title text,repository text,branch text,chunks_json text,typed_refs_json text,prior_events_json text,partial integer)`,
		`create virtual table activity_fts using fts5(activity_alias unindexed,text,tokenize='unicode61 remove_diacritics 2')`,
		`insert into activities values('A1','E1','codex','S1','2026-11-20T00:00:00Z','completed',null,'Synthetic title','sample','feature-7','["Please review https://example.org/sample/issues/7"]','["https://example.org/sample/issues/7"]','[]',0)`,
		`insert into activity_fts values('A1','Synthetic title Please review sample')`,
		`insert into activities values('A2','E2','codex','S2','2026-12-02T10:00:00Z','completed',null,'Synthetic title','sample','feature-7','["Please review https://example.org/sample/issues/7"]','["https://example.org/sample/issues/7"]','[]',0)`,
		`insert into activity_fts values('A2','Synthetic title Please review sample')`,
	}
	for _, q := range statements {
		if _, e = db.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	db.Close()
	manifest := filepath.Join(dir, "manifest.json")
	graph := filepath.Join(dir, "graph.json")
	if e = os.WriteFile(manifest, []byte(`{"tasks":{"T1":{"url":"https://example.org/sample/issues/7","titles":["Synthetic title"],"intervals":[{"start":"2026-11-20T00:00:00Z","end":"2026-11-21T00:00:00Z"}]}}}`), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(graph, []byte(`{"nodes":[],"edges":[]}`), 0600); e != nil {
		t.Fatal(e)
	}
	out := filepath.Join(dir, "output")
	if e = Run(Inputs{CohortStartUTC: "2026-11-17T00:00:00Z", CutoffUTC: "2026-12-02T00:00:00Z", ActivityDB: dbpath, Manifest: manifest, Graph: graph}, out); e != nil {
		t.Fatal(e)
	}
	var retrieval struct {
		Tasks map[string]struct {
			Offers map[string][]string `json:"offers"`
			Exact  int                 `json:"exact_ref_count"`
		} `json:"tasks"`
	}
	if e = readJSON(filepath.Join(out, "retrieval-frozen-v2.json"), &retrieval); e != nil {
		t.Fatal(e)
	}
	if retrieval.Tasks["T1"].Exact != 1 || !reflect.DeepEqual(retrieval.Tasks["T1"].Offers["200"], []string{"A1"}) {
		t.Fatalf("exact retrieval mismatch: %v", retrieval.Tasks["T1"].Offers)
	}
	laterOut := filepath.Join(dir, "later")
	if e = Run(Inputs{ActivityDB: dbpath, Manifest: manifest, Graph: graph, CohortStartUTC: "2026-11-17T00:00:00Z", CutoffUTC: "2026-12-03T00:00:00Z"}, laterOut); e != nil {
		t.Fatal(e)
	}
	var later struct {
		ActivityCount int `json:"activity_count"`
		Policy        struct {
			Bounds []string `json:"activity_cohort_utc"`
		} `json:"policy"`
	}
	if e = readJSON(filepath.Join(laterOut, "retrieval-frozen-v2.json"), &later); e != nil {
		t.Fatal(e)
	}
	if later.ActivityCount != 2 || !reflect.DeepEqual(later.Policy.Bounds, []string{"2026-11-17T00:00:00Z", "2026-12-03T00:00:00Z"}) {
		t.Fatalf("later cohort: %+v", later)
	}
	var laterOffers struct {
		Tasks map[string]struct {
			Offers map[string][]string `json:"offers"`
		} `json:"tasks"`
	}
	if e = readJSON(filepath.Join(laterOut, "retrieval-frozen-v2.json"), &laterOffers); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(laterOffers.Tasks["T1"].Offers["200"], []string{"A1", "A2"}) {
		t.Fatalf("later retrieval candidates: %#v", laterOffers.Tasks["T1"].Offers)
	}
	if e = Run(Inputs{ActivityDB: dbpath, Manifest: manifest, Graph: graph, CohortStartUTC: "2026-12-03T00:00:00Z", CutoffUTC: "2026-12-02T00:00:00Z"}, filepath.Join(dir, "bad-window")); e == nil {
		t.Fatal("accepted reversed cohort")
	}
	var payload struct {
		Cases   []any `json:"cases"`
		Catalog []any `json:"task_catalog"`
	}
	if e = readJSON(filepath.Join(out, "provider-input-draft-v4.json"), &payload); e != nil {
		t.Fatal(e)
	}
	if len(payload.Cases) != 0 || len(payload.Catalog) != 1 {
		t.Fatalf("expected deterministic bypass and one locally validated task, got %d cases %d tasks", len(payload.Cases), len(payload.Catalog))
	}
	wire, e := SerializeBatch([]byte("HEADER\n"), map[string]any{"text": "<safe>"})
	if e != nil {
		t.Fatal(e)
	}
	if string(wire) != "HEADER\n{\"text\":\"<safe>\"}\n" {
		t.Fatal("wire escaping or delimiter mismatch")
	}
}

func TestPythonHelpers(t *testing.T) {
	if got := words("The fix fix issue 123 ABC-def Russian_слово"); !reflect.DeepEqual(got, map[string]bool{"abc-def": true, "russian_слово": true}) {
		t.Fatalf("words: %v", got)
	}
	if got := exactDecision("Please review https://example.org/issues/1", "https://example.org/issues/1", []string{"https://example.org/issues/1"}); got != "direct_review_or_investigation" {
		t.Fatal(got)
	}
	chunks, partial := salient([]string{"first", "middle relevant", "last"}, map[string]bool{"relevant": true}, 100)
	if !reflect.DeepEqual(chunks, []string{"first", "middle relevant", "last"}) || partial {
		t.Fatalf("salient %v %v", chunks, partial)
	}
}

func TestBatchMetadataOnlyOfferedAndIncidentTasks(t *testing.T) {
	catalog := []any{
		map[string]any{"id": "T1", "description_excerpt": "offered"},
		map[string]any{"id": "T2", "description_excerpt": "neighbor"},
		map[string]any{"id": "T3", "description_excerpt": "unrelated"},
		map[string]any{"id": "T4", "description_excerpt": "second hop"},
	}
	edges := []any{
		map[string]any{"from_id": "T2", "to_id": "T1", "kind": "blocks"},
		map[string]any{"from_id": "T2", "to_id": "T4", "kind": "related"},
		map[string]any{"from_id": "T3", "to_id": "T4", "kind": "related"},
	}
	cases := []any{map[string]any{"task_options": []string{"T1"}}}
	gotCatalog, gotEdges := batchMetadata(catalog, edges, cases)
	if len(gotCatalog) != 2 || !reflect.DeepEqual(gotCatalog[0], catalog[0]) || !reflect.DeepEqual(gotCatalog[1], catalog[1]) || len(gotEdges) != 1 || !reflect.DeepEqual(gotEdges[0], edges[0]) {
		t.Fatalf("unrelated metadata or incident relationship lost: catalog=%d edges=%d", len(gotCatalog), len(gotEdges))
	}
	if len(cases[0].(map[string]any)["task_options"].([]string)) != 1 || len(catalog) != 4 || len(edges) != 3 {
		t.Fatal("source data mutated")
	}
}

func TestBatchMetadataRetainsDeterministicOfferWithoutModelCase(t *testing.T) {
	catalog := []any{map[string]any{"id": "T1"}, map[string]any{"id": "T2"}}
	offers := map[string]map[string]any{"A1": {"T1": map[string]any{"status": "deterministic"}}}
	got, _ := batchMetadata(catalog, []any{}, []any{}, offers)
	if len(got) != 1 || !reflect.DeepEqual(got[0], catalog[0]) {
		t.Fatalf("deterministic offer lost from validation catalog: %d", len(got))
	}
}

func TestCapturedWireOfflineMetadataProjection(t *testing.T) {
	path := os.Getenv("CLOCKOLI_CAPTURED_BATCH_WIRE")
	if path == "" {
		t.Skip("restricted captured wire not configured")
	}
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(old) != 218381 || fmt.Sprintf("%x", sha256.Sum256(old)) != "0753aa4fb24bcde338fd701a41f4ce7071fa57cb05a8fea394963d395b051624" {
		t.Fatal("captured wire does not match pinned bytes")
	}
	cases, err := attributionprovider.ValidateBatchWire(old)
	if err != nil || len(cases) != 1 {
		t.Fatalf("captured wire structural validation: %v cases=%d", err, len(cases))
	}
	prefix := []byte(attributionprovider.BatchPreamble)
	var payload map[string]any
	if !bytes.HasPrefix(old, prefix) || json.Unmarshal(old[len(prefix):], &payload) != nil {
		t.Fatal("captured JSON malformed")
	}
	baseline, err := SerializeBatch(prefix, payload)
	if err != nil || !bytes.Equal(baseline, old) {
		t.Fatal("Python/Go original serializer byte parity failed")
	}
	catalog := payload["task_catalog"].([]any)
	if len(catalog) != 786 || len(payload["task_relationships"].([]any)) != 0 {
		t.Fatal("captured catalog or graph count changed")
	}
	options := []any{map[string]any{"task_options": cases[0].TaskOptions}}
	payload["task_catalog"], payload["task_relationships"] = batchMetadata(catalog, payload["task_relationships"].([]any), options)
	projected, err := SerializeBatch(prefix, payload)
	if err != nil || len(projected) != 2253 || fmt.Sprintf("%x", sha256.Sum256(projected)) != "2857e4cf5a440676de3e025e6492a5b38a2c05c39391010d62f162955b59bddc" {
		t.Fatal("projected wire differs from independent Python offline serialization")
	}
	got, err := attributionprovider.ValidateBatchWire(projected)
	if err != nil || !reflect.DeepEqual(got, cases) {
		t.Fatal("projected offered options failed provider validation")
	}
}

// The reference artifacts are private and never copied into this repository.
func TestFrozenOfflineParity(t *testing.T) {
	root := os.Getenv("CLOCKOLI_PARITY_ROOT")
	if root == "" {
		t.Skip("private frozen inputs not configured")
	}
	inputs := Inputs{CohortStartUTC: "2026-11-17T00:00:00Z", CutoffUTC: "2026-12-02T00:00:00Z", ActivityDB: filepath.Join(root, "activity.sqlite"), Manifest: os.Getenv("CLOCKOLI_PARITY_MANIFEST"), Graph: os.Getenv("CLOCKOLI_PARITY_GRAPH")}
	if inputs.Manifest == "" || inputs.Graph == "" {
		t.Fatal("manifest and graph must be explicit")
	}
	out := t.TempDir()
	if p := os.Getenv("CLOCKOLI_PARITY_OUTPUT"); p != "" {
		out = p
	}
	if err := Run(inputs, out); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"retrieval-frozen-v2.json", "provider-input-draft-v4.json", "preflight-trace-v4.json"} {
		got, e := os.ReadFile(filepath.Join(out, name))
		if e != nil {
			t.Fatal(e)
		}
		want, e := os.ReadFile(filepath.Join(root, name))
		if e != nil {
			t.Fatal(e)
		}
		var a, b any
		if e = json.Unmarshal(got, &a); e != nil {
			t.Fatal(e)
		}
		if e = json.Unmarshal(want, &b); e != nil {
			t.Fatal(e)
		}
		if name == "retrieval-frozen-v2.json" {
			for _, key := range []string{"build_seconds", "peak_rss_bytes"} {
				delete(a.(map[string]any), key)
				delete(b.(map[string]any), key)
			}
		}
		if name == "preflight-trace-v4.json" {
			delete(a.(map[string]any), "retrieval_sha256")
			delete(b.(map[string]any), "retrieval_sha256")
		}
		if name == "provider-input-draft-v4.json" {
			// The frozen Python draft is the full-catalog baseline. Project only
			// provider-visible metadata; cases, options and instructions stay exact.
			golden := b.(map[string]any)
			selected := a.(map[string]any)
			options := []any{}
			for _, raw := range selected["cases"].([]any) {
				ids := []string{}
				for _, id := range raw.(map[string]any)["task_options"].([]any) {
					ids = append(ids, id.(string))
				}
				options = append(options, map[string]any{"task_options": ids})
			}
			golden["task_catalog"], golden["task_relationships"] = batchMetadata(golden["task_catalog"].([]any), golden["task_relationships"].([]any), options)
		}
		if !reflect.DeepEqual(a, b) {
			differences := []string{}
			compareJSON("", a, b, &differences)
			if len(differences) > 20 {
				differences = differences[:20]
			}
			t.Errorf("semantic mismatch %s: got %d bytes expected %d; first paths %v", name, len(got), len(want), differences)
		}
		if name == "provider-input-draft-v4.json" {
			projected, err := marshalPythonJSON(b)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, projected) {
				t.Errorf("provider draft byte mismatch: got %d, projected %d", len(got), len(projected))
			}
			if wirePath := os.Getenv("CLOCKOLI_PARITY_WIRE"); wirePath != "" {
				wire, err := os.ReadFile(wirePath)
				if err != nil {
					t.Fatal(err)
				}
				at := bytes.Index(wire, want)
				if at < 0 {
					t.Fatal("frozen draft not found in frozen wire")
				}
				built, err := SerializeBatch(wire[:at], b)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(built, append(append([]byte(nil), wire[:at]...), append(projected, '\n')...)) {
					t.Errorf("projected batch wire mismatch: got %d", len(built))
				}
			}
		}
	}
}
