package attributionparity

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/attributioncorpus"
	"github.com/Clockoli/cli/internal/attributionnative"
	"github.com/Clockoli/cli/internal/attributionsource"
	_ "modernc.org/sqlite"
)

// A session can begin before the cohort. Its old direct-user text must not
// become a predecessor in the exact provider case for a later native message.
func TestOpenCodeCohortExcludesOldPredecessorFromSerializedCase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	put := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const old = "OLD_CANARY synthetic cohort retention work"
	const current = "Continue issues synthetic cohort retention work"
	const cohort = "2026-12-01T00:00:00Z"
	const cutoff = "2026-12-04T00:00:00Z"
	nativePath := filepath.Join(dir, "opencode.sqlite")
	db, err := sql.Open("sqlite", nativePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE session(id TEXT); CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT); CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);`,
		`INSERT INTO session VALUES('s'); INSERT INTO message VALUES('old','s',1795996800000,'{"role":"user"}'); INSERT INTO message VALUES('new','s',1796169600000,'{"role":"user"}');`,
		`INSERT INTO part VALUES('p0','old','s','{"type":"text","text":"` + old + `"}',1795996800000); INSERT INTO part VALUES('p1','new','s','{"type":"text","text":"` + current + `"}',1796169600000);`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	inventory, _ := json.Marshal(map[string]attributionsource.Entry{"O1": {Agent: "opencode", NativeSessionID: "s", SourcePath: nativePath}})
	inv := put("inventory.json", string(inventory))
	idKey := put("identity.key", "synthetic-id-key")
	aliasKey := put("alias.key", "synthetic-alias-key")
	state := filepath.Join(dir, "hermes.sqlite")
	hdb, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hdb.Exec(`CREATE TABLE sessions(id TEXT,started_at REAL,ended_at REAL,title TEXT,cwd TEXT,git_repo_root TEXT,git_branch TEXT,parent_session_id TEXT); CREATE TABLE messages(id INTEGER,session_id TEXT,timestamp REAL,content TEXT,message_uid TEXT,role TEXT,display_kind TEXT,_compressed_summary INTEGER)`); err != nil {
		t.Fatal(err)
	}
	hdb.Close()
	index := filepath.Join(dir, "index.sqlite")
	if _, err := attributionsource.Build(ctx, attributionsource.Config{SourceMap: inv, IdentityKey: idKey, HermesState: state, Output: index, TitlesOutput: filepath.Join(dir, "titles.sqlite"), CohortStartUTC: cohort, CutoffUTC: cutoff}); err != nil {
		t.Fatal(err)
	}
	idx, err := sql.Open("sqlite", index)
	if err != nil {
		t.Fatal(err)
	}
	var sessionStart string
	if err := idx.QueryRow(`SELECT started_utc FROM sources WHERE source_id='O1'`).Scan(&sessionStart); err != nil || sessionStart != "2026-11-30T00:00:00.000Z" {
		t.Fatalf("native session start lost: %q %v", sessionStart, err)
	}
	idx.Close()
	corpus := filepath.Join(dir, "corpus.sqlite")
	if _, err := attributioncorpus.Build(ctx, attributioncorpus.Config{SourceIndex: index, Inventory: inv, HermesState: state, IdentityKey: idKey, AliasKey: aliasKey, Output: corpus, CohortStartUTC: cohort, CutoffUTC: cutoff}); err != nil {
		t.Fatal(err)
	}
	activityDB := filepath.Join(dir, "activity.sqlite")
	if _, err := attributionnative.Build(ctx, attributionnative.Config{Corpus: corpus, SourceIndex: index, Inventory: inv, HermesState: state, IdentityKey: idKey, AliasKey: aliasKey, Output: activityDB, CohortStartUTC: cohort, CutoffUTC: cutoff}); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct{ path, query string }{
		{index, "SELECT request FROM segments"},
		{corpus, "SELECT chunks_json FROM segments"},
		{activityDB, "SELECT chunks_json FROM activities"},
	} {
		db, err := sql.Open("sqlite", check.path)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query(check.query)
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for rows.Next() {
			var text string
			if err := rows.Scan(&text); err != nil {
				t.Fatal(err)
			}
			found = append(found, text)
		}
		rows.Close()
		db.Close()
		if len(found) != 1 || !strings.Contains(found[0], current) || strings.Contains(found[0], old) {
			t.Fatalf("%s cohort rows: %q", check.path, found)
		}
	}
	activities, err := sql.Open("sqlite", activityDB)
	if err != nil {
		t.Fatal(err)
	}
	var start, end, turn sql.NullString
	if err := activities.QueryRow(`SELECT native_start,native_end,native_turn_alias FROM activities`).Scan(&start, &end, &turn); err != nil || start.Valid || end.Valid || turn.Valid {
		t.Fatalf("OpenCode boundary invented a native turn: %v %v %v (%v)", start, end, turn, err)
	}
	activities.Close()
	// The real retrieval/preflight serializer must not resurrect the old row as
	// preceding_user_context merely because both messages share a native session.
	manifest := put("manifest.json", `{"tasks":{"T1":{"url":"https://example.org/sample/issues/7","titles":["Synthetic cohort retention work"],"intervals":[{"start":"2026-12-02T00:00:00Z","end":"2026-12-03T00:00:00Z"}]}}}`)
	graph := put("graph.json", `{"nodes":[],"edges":[]}`)
	out := filepath.Join(dir, "draft")
	if err := Run(Inputs{ActivityDB: activityDB, Manifest: manifest, Graph: graph, CohortStartUTC: cohort, CutoffUTC: cutoff}, out); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(filepath.Join(out, "provider-input-draft-v4.json"))
	if err != nil {
		t.Fatal(err)
	}
	var draft struct {
		Cases []struct {
			Activity struct {
				Agent    string   `json:"agent"`
				Status   string   `json:"native_status"`
				Segments []string `json:"direct_user_segments"`
				Prior    []any    `json:"preceding_user_context"`
			} `json:"activity"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(payload, &draft); err != nil {
		t.Fatal(err)
	}
	if len(draft.Cases) != 1 || draft.Cases[0].Activity.Agent != "opencode" || draft.Cases[0].Activity.Status != "user_message_boundary_only" || len(draft.Cases[0].Activity.Segments) == 0 || len(draft.Cases[0].Activity.Prior) != 0 {
		t.Fatalf("unexpected case count/native evidence/prior context: %+v", draft.Cases)
	}
	var fullDraft any
	if err := json.Unmarshal(payload, &fullDraft); err != nil {
		t.Fatal(err)
	}
	wire, err := SerializeBatch([]byte("synthetic preamble\n"), fullDraft)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(payload, []byte(old)) || bytes.Contains(wire, []byte(old)) || !bytes.Contains(wire, []byte(current)) {
		t.Fatal("old canary leaked or in-window direct request missing from serialized provider case")
	}
	// A reused/legacy activity index can still contain an old predecessor.
	// Preflight must not trust its prior_events_json across cohort boundaries.
	db, err = sql.Open("sqlite", activityDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO activities(activity_alias,event_alias,agent,logical_alias,utc,native_status,chunks_json,typed_refs_json,prior_events_json,partial) SELECT 'Aold','Eold',agent,logical_alias,'2026-11-30T00:00:00.000Z',native_status,?, '[]','[]',0 FROM activities LIMIT 1`, `["`+old+`"]`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE activities SET prior_events_json='["Aold"]' WHERE activity_alias!='Aold'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	legacyOut := filepath.Join(dir, "legacy-draft")
	if err := Run(Inputs{ActivityDB: activityDB, Manifest: manifest, Graph: graph, CohortStartUTC: cohort, CutoffUTC: cutoff}, legacyOut); err != nil {
		t.Fatal(err)
	}
	legacy, err := os.ReadFile(filepath.Join(legacyOut, "provider-input-draft-v4.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(legacy, []byte(old)) || !bytes.Contains(legacy, []byte(current)) {
		t.Fatal("legacy out-of-cohort predecessor reached provider draft")
	}
	// A valid zero-millisecond bound is serialized without ".000" in the
	// retrieval policy. Preflight must select the same boundary activity.
	db, err = sql.Open("sqlite", activityDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE activities SET utc='2026-12-01T00:00:00.000Z' WHERE activity_alias!='Aold'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	boundaryOut := filepath.Join(dir, "boundary-draft")
	if err := Run(Inputs{ActivityDB: activityDB, Manifest: manifest, Graph: graph, CohortStartUTC: cohort, CutoffUTC: cutoff}, boundaryOut); err != nil {
		t.Fatal(err)
	}
	boundary, err := os.ReadFile(filepath.Join(boundaryOut, "provider-input-draft-v4.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(boundary, []byte(current)) || bytes.Contains(boundary, []byte(old)) {
		t.Fatal("cohort-boundary activity omitted from provider draft or old predecessor leaked")
	}
}
