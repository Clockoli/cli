package clockoli

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestRunPreparationClaudeBytesChangeRevision(t *testing.T) {
	dir := t.TempDir()
	put := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	path := put("claude.jsonl", `{"type":"user","sessionId":"native","timestamp":"2026-11-25T10:00:00Z"}`+"\n")
	config := AttributionRunPreparation{SourceMap: put("map", "{}"), IdentityKey: put("identity", "id"), AliasKey: put("alias", "alias"), HermesState: put("state", "state"), Graph: put("graph", "{}")}
	inventory := map[string]attributionsource.Entry{"C1": {Agent: "claude", SourcePath: path, NativeSessionID: "native"}}
	before, err := runPreparationInputs(clockolitime.AttributionSnapshot{}, config, inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"native","timestamp":"2026-11-25T10:00:01Z"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	after, err := runPreparationInputs(clockolitime.AttributionSnapshot{}, config, inventory)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("changed Claude source reused sealed preparation")
	}
}

func TestPrepareClaudeCollectsAndMapsNativeUserBeforeProvider(t *testing.T) {
	ctx := context.Background()
	export := timeExport(t)
	dir := t.TempDir()
	private := filepath.Join(dir, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, body string) string {
		t.Helper()
		p := filepath.Join(private, name)
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	journal := put("claude.jsonl", `{"type":"user","sessionId":"native-c","timestamp":"2026-11-20T00:00:02Z","message":{"role":"user","content":"Fix Private task title"}}`+"\n")
	mapBytes, _ := json.Marshal(map[string]attributionsource.Entry{"C1": {Agent: "claude", SourcePath: journal, NativeSessionID: "native-c"}})
	state := filepath.Join(private, "state.sqlite")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer)`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(private, "store")
	if err := os.Mkdir(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	c := AttributionRunPreparation{DB: filepath.Join(storeDir, "activity.sqlite"), Directory: export, StorageLogin: "tester", Destination: "local:fixture", ActorKind: "human", ActorID: "github:123", AttestUnfiltered: true, SourceMap: put("map.json", string(mapBytes)), IdentityKey: put("identity.key", "synthetic-identity-key"), AliasKey: put("alias.key", "synthetic-alias-key"), HermesState: state, Graph: put("graph.json", `{"nodes":[],"edges":[]}`), Output: filepath.Join(private, "prepared"), CohortStartUTC: "2026-08-01T00:00:00Z", CutoffUTC: "2026-12-01T00:00:00Z"}
	prepared, err := PrepareAttributionRun(ctx, c)
	if err != nil {
		t.Fatalf("Claude native user was not prepared: %v", err)
	}
	store, err := activitystore.OpenExisting(ctx, attributionOptions(c.DB))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sid, err := store.SourceID("claude", "jsonl", journal)
	if err != nil {
		t.Fatal(err)
	}
	cursor, ok, err := store.Cursor(ctx, sid)
	if err != nil || !ok || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize {
		t.Fatalf("Claude collection not complete: %+v %v %v", cursor, ok, err)
	}
	if _, err := os.Stat(filepath.Join(c.Output, "complete.json")); err != nil {
		t.Fatal("complete Claude preparation was not sealed", err)
	}
	activity, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(prepared.Port, "activity.sqlite"))+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	var nativeUsers int
	if err := activity.QueryRow(`select count(*) from activities where agent='claude' and native_status='no_reliable_native_turn'`).Scan(&nativeUsers); err != nil {
		t.Fatal(err)
	}
	if err := activity.Close(); err != nil {
		t.Fatal(err)
	}
	if nativeUsers != 1 {
		t.Fatalf("Claude user not represented in native activity: %d", nativeUsers)
	}
	for name, entries := range map[string]map[string]attributionsource.Entry{
		"missing":   {"C1": {Agent: "claude", SourcePath: journal}},
		"ambiguous": {"C1": {Agent: "claude", SourcePath: journal, NativeSessionID: "native-c"}, "C2": {Agent: "claude", SourcePath: filepath.Join(private, "other.jsonl"), NativeSessionID: "native-c"}},
	} {
		encoded, _ := json.Marshal(entries)
		c.SourceMap = put(name+"-map.json", string(encoded))
		c.Output = filepath.Join(private, name+"-prepared")
		if _, err := PrepareAttributionRun(ctx, c); err == nil || !strings.Contains(err.Error(), "invalid selected Claude source or session") {
			t.Fatalf("%s native session accepted: %v", name, err)
		}
		if _, err := os.Stat(c.Output); !os.IsNotExist(err) {
			t.Fatalf("%s invalid source created provider workspace", name)
		}
	}
}
