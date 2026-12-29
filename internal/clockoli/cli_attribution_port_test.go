package clockoli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestPortOfflineBuildsPythonBatchWithoutInference(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	activity := filepath.Join(dir, "activity.sqlite")
	db, err := sql.Open("sqlite", activity)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`create table activities(activity_alias text primary key,event_alias text,agent text,logical_alias text,utc text,native_status text,native_turn_alias text,title text,repository text,branch text,chunks_json text,typed_refs_json text,prior_events_json text,partial integer)`,
		`create virtual table activity_fts using fts5(activity_alias unindexed,text,tokenize='unicode61 remove_diacritics 2')`,
		`insert into activities values('A1','E1','codex','S1','2026-11-20T00:00:00Z','completed',null,'Synthetic title','sample','feature-7','["Please review https://example.org/sample/issues/7"]','["https://example.org/sample/issues/7"]','[]',0)`,
		`insert into activity_fts values('A1','Synthetic title Please review sample')`,
	} {
		if _, err = db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "manifest.json")
	graph := filepath.Join(dir, "graph.json")
	if err = os.WriteFile(manifest, []byte(`{"tasks":{"T1":{"url":"https://example.org/sample/issues/7","titles":["Synthetic title"],"intervals":[{"start":"2026-11-20T00:00:00Z","end":"2026-11-21T00:00:00Z"}]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(graph, []byte(`{"nodes":[],"edges":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "offline")
	var stdout, stderr bytes.Buffer
	args := []string{"attribution", "port-offline", "--activity-db", activity, "--manifest", manifest, "--graph", graph, "--output", out}
	if code := Run(append(args, "--cohort-start-utc", "2026-11-19T00:00:00Z", "--cutoff-utc", "2026-11-21T00:00:00Z"), &stdout, &stderr); code != 0 {
		t.Fatalf("offline command failed with code %d and stderr %q", code, stderr.String())
	}
	wire, err := os.ReadFile(filepath.Join(out, "provider-wire-stdin.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(wire, []byte("You are a bounded task-attribution classifier")) || !bytes.HasSuffix(wire, []byte("\n")) || !bytes.Contains(wire, []byte(`"task_catalog"`)) {
		t.Fatal("batch wire was not written with the reference prompt")
	}
	if code := Run(append(args, "--cohort-start-utc", "2026-11-19T00:00:00Z", "--cutoff-utc", "2026-11-21T00:00:00Z"), &stdout, &stderr); code == 0 {
		t.Fatal("offline command overwrote private output")
	}
}

func TestPortPrepareBuildsSourceCorpusActivityAndOneBatch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, text string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	key := put("identity.key", "synthetic-identity-key")
	alias := put("alias.key", "synthetic-alias-key")
	journal := put("journal.jsonl", `{"timestamp":"2026-11-20T00:00:00Z","type":"session_meta","payload":{"id":"synthetic","git":{"repository_url":"https://github.com/Team/Repo.git","branch":"feature/widget"}}}`+"\n"+
		`{"timestamp":"2026-11-20T00:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn"}}`+"\n"+
		`{"timestamp":"2026-11-20T00:00:02Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix the widget in the settings panel for issue 42"}]}}`+"\n"+
		`{"timestamp":"2026-11-20T00:00:03Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn"}}`+"\n")
	encoded, err := json.Marshal(map[string]any{"C1": map[string]any{"agent": "codex", "source_path": journal}})
	if err != nil {
		t.Fatal(err)
	}
	mapPath := put("map.json", string(encoded))
	state := filepath.Join(dir, "state.sqlite")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	manifest := put("manifest.json", `{"tasks":{"T1":{"url":"https://github.com/Team/Repo/issues/42","titles":["Fix widget in settings panel"],"intervals":[{"start":"2026-11-20T00:00:00Z","end":"2026-11-21T00:00:00Z"}]}}}`)
	graph := put("graph.json", `{"nodes":[],"edges":[]}`)
	out := filepath.Join(dir, "prepared")
	var stdout, stderr bytes.Buffer
	args := []string{"attribution", "port-prepare", "--source-map", mapPath, "--identity-key", key, "--alias-key", alias, "--hermes-state", state, "--manifest", manifest, "--graph", graph, "--output", out}
	if code := Run(append(args, "--cohort-start-utc", "2026-11-19T00:00:00Z", "--cutoff-utc", "2026-11-21T00:00:00Z"), &stdout, &stderr); code != 0 {
		t.Fatalf("port-prepare code %d stderr %q", code, stderr.String())
	}
	for _, name := range []string{"index.sqlite", "titles.sqlite", "segments.sqlite", "activity.sqlite", filepath.Join("batch", "provider-wire-stdin.txt")} {
		if info, err := os.Stat(filepath.Join(out, name)); err != nil || privatefs.Perm(filepath.Join(out, name), info)&0077 != 0 {
			t.Fatalf("missing or exposed %s: %v", name, err)
		}
	}
	wire, err := os.ReadFile(filepath.Join(out, "batch", "provider-wire-stdin.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(wire, []byte("You are a bounded task-attribution classifier")) {
		t.Fatal("missing exact batch prompt")
	}
	// An explicit Z-form boundary must include a native activity stored in
	// millisecond form, rather than incorrectly reporting an empty cohort.
	explicit := append(append([]string(nil), args...), "--cohort-start-utc", "2026-11-20T00:00:02Z", "--cutoff-utc", "2026-11-20T00:00:04Z")
	for i := range explicit {
		if explicit[i] == "--output" {
			explicit[i+1] = out + "-explicit"
			break
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(explicit, &stdout, &stderr); code != 0 {
		t.Fatalf("explicit boundary port-prepare code %d stderr %q", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(out+"-explicit", "batch", "provider-wire-stdin.txt")); err != nil {
		t.Fatalf("explicit Z boundary lost millisecond native activity: %v", err)
	}
	empty := append([]string(nil), explicit...)
	for i := range empty {
		switch empty[i] {
		case "--output":
			empty[i+1] = out + "-empty"
		case "--cohort-start-utc":
			empty[i+1] = "2026-12-03T00:00:00Z"
		case "--cutoff-utc":
			empty[i+1] = "2026-12-04T00:00:00Z"
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(empty, &stdout, &stderr); code == 0 {
		t.Fatal("explicit port-prepare claimed success without a provider wire")
	}
	if _, err := os.Stat(filepath.Join(out+"-empty", "batch", "provider-wire-stdin.txt")); !os.IsNotExist(err) {
		t.Fatalf("empty cohort fabricated a provider wire: %v", err)
	}
	if code := Run(append(args, "--cohort-start-utc", "2026-11-19T00:00:00Z", "--cutoff-utc", "2026-11-21T00:00:00Z"), &stdout, &stderr); code == 0 {
		t.Fatal("existing output overwritten")
	}
}
