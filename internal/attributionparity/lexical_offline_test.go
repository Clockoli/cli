package attributionparity

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneralLexicalOfflineImportedTaskWithoutIdentityInUserText(t *testing.T) {
	dir := t.TempDir()
	dbpath := filepath.Join(dir, "activity.sqlite")
	db, err := sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`create table activities(activity_alias text primary key,event_alias text,agent text,logical_alias text,utc text,native_status text,native_turn_alias text,title text,repository text,branch text,chunks_json text,typed_refs_json text,prior_events_json text,partial integer)`,
		`create virtual table activity_fts using fts5(activity_alias unindexed,text,tokenize='unicode61 remove_diacritics 2')`,
		`insert into activities values('A','E','codex','S','2026-12-10T12:00:00.000Z','completed',null,null,'unrelated-repository',null,'["Implement durable snapshot cursor reconciliation"]','[]','[]',0)`,
		`insert into activity_fts values('A','Implement durable snapshot cursor reconciliation')`,
	} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	slug := "owner/project/durable-snapshot-cursor-reconciliation"
	manifest, _ := json.Marshal(map[string]any{"tasks": map[string]any{"T": map[string]any{"url": slug, "titles": []string{"Durable snapshot cursor reconciliation"}, "intervals": []any{map[string]string{"start": "2026-08-20T00:00:00Z", "end": "2026-08-21T00:00:00Z"}}}}})
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	m := write("manifest.json", manifest)
	g := write("graph.json", []byte(`{"nodes":[],"edges":[]}`))
	strict := filepath.Join(dir, "strict")
	if err := Run(Inputs{ActivityDB: dbpath, Manifest: m, Graph: g, CohortStartUTC: "2026-12-10T00:00:00Z", CutoffUTC: "2026-12-11T00:00:00Z"}, strict); err != nil {
		t.Fatal(err)
	}
	general := filepath.Join(dir, "general")
	if err := Run(Inputs{ActivityDB: dbpath, Manifest: m, Graph: g, CohortStartUTC: "2026-12-10T00:00:00Z", CutoffUTC: "2026-12-11T00:00:00Z", Policy: GeneralLexicalPolicy}, general); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir  string
		want int
	}{{strict, 0}, {general, 1}} {
		var draft struct {
			Cases []struct {
				Options  []string `json:"task_options"`
				Activity struct {
					Segments []string `json:"direct_user_segments"`
				} `json:"activity"`
			} `json:"cases"`
		}
		if err := readJSON(filepath.Join(tc.dir, "provider-input-draft-v4.json"), &draft); err != nil {
			t.Fatal(err)
		}
		if len(draft.Cases) != tc.want {
			t.Fatalf("%s cases=%d want=%d", tc.dir, len(draft.Cases), tc.want)
		}
		if tc.want == 1 && (len(draft.Cases[0].Options) != 1 || draft.Cases[0].Options[0] != "T" || len(draft.Cases[0].Activity.Segments) == 0 || strings.Contains(strings.Join(draft.Cases[0].Activity.Segments, " "), slug)) {
			t.Fatal("identity leaked into direct user text or option missing")
		}
	}
}
