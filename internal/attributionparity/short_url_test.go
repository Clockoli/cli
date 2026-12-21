package attributionparity

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestShortHTTPTaskURLDoesNotAssumeGitHubPath(t *testing.T) {
	root := t.TempDir()
	activity := filepath.Join(root, "activity.sqlite")
	db, err := sql.Open("sqlite", activity)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE TABLE activities(activity_alias text primary key,event_alias text,agent text,logical_alias text,utc text,native_status text,native_turn_alias text,title text,repository text,branch text,chunks_json text,typed_refs_json text,prior_events_json text,partial integer)`,
		`CREATE VIRTUAL TABLE activity_fts USING fts5(activity_alias unindexed,text,tokenize='unicode61 remove_diacritics 2')`,
		`INSERT INTO activities VALUES('A1','E1','codex','S1','2026-11-20T00:00:00Z','completed',null,'Synthetic task',null,null,'["Please review https://example.org/a"]','["https://example.org/a"]','[]',0)`,
		`INSERT INTO activity_fts VALUES('A1','Synthetic task Please review')`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "manifest.json")
	graph := filepath.Join(root, "graph.json")
	if err := os.WriteFile(manifest, []byte(`{"tasks":{"T1":{"url":"https://example.org/a","titles":["Synthetic task"],"intervals":[{"start":"2026-11-20T00:00:00Z","end":"2026-11-21T00:00:00Z"}]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(graph, []byte(`{"nodes":[],"edges":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(Inputs{CohortStartUTC: "2026-11-17T00:00:00Z", CutoffUTC: "2026-12-02T00:00:00Z", ActivityDB: activity, Manifest: manifest, Graph: graph}, filepath.Join(root, "output")); err != nil {
		t.Fatalf("short HTTP task URL rejected: %v", err)
	}
}
