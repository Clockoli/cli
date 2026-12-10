package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestAutomaticSyncBridgeFakeCodexAndReplay(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, false, false, false, false, false)
}

func TestAutomaticSyncBridgeLiveHermesWAL(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, true, false, false, false, false, false, false)
}

func TestAutomaticSyncPartialHermesDoesNotBlockCompleteCodex(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, true, false, false, false, true, false, false)
}

func TestAutomaticSyncBridgeMissingCodexConfig(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, true, false, false, false, false, false)
}

func TestAutomaticSyncBridgeOpenCodeSQLiteFakeAndReplay(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, true, false, false, false, false)
}
func TestAutomaticSyncBridgeOpenCodeWALTextChangeNoStaleReplay(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, true, true, false, false, false)
}

func TestAutomaticSyncBridgeFourAgentsAndReplay(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, true, false, true, false, false, false, false)
}

func TestAutomaticSyncPersistentMissingSourceRemainsPartial(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, false, false, false, true, false)
}

func TestAutomaticSyncCompleteButUnsealableHermesDoesNotBlockCodex(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, true, false, false, false, false, false, true)
}

func testAutomaticSyncBridgeFakeCodexAndReplay(t *testing.T, withHermes, missingConfig, withOpenCode, changeText, partialHermes, missingAfterReplay, sealFailure bool) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS Codex adapter")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "absent-claude"))
	if withHermes && (withOpenCode || partialHermes) {
		claudeRoot := filepath.Join(home, "claude")
		t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)
		claudeJournal := filepath.Join(claudeRoot, "projects", "synthetic", "session.jsonl")
		if err := os.MkdirAll(filepath.Dir(claudeJournal), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(claudeJournal, []byte(`{"type":"user","sessionId":"native-claude","timestamp":"2026-11-20T00:00:04Z","message":{"role":"user","content":"Fix private task title feature"}}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if partialHermes {
			if err := os.WriteFile(filepath.Join(filepath.Dir(claudeJournal), "bad.jsonl"), []byte("invalid synthetic journal\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	hermesHome := filepath.Join(home, "absent-hermes")
	t.Setenv("HERMES_HOME", hermesHome)
	if withHermes {
		live, _ := syntheticLiveHermes(t, hermesHome, ".")
		defer live.Close()
		if withOpenCode {
			if _, err := live.Exec(`UPDATE sessions SET created_source='tui' WHERE id='synthetic'; UPDATE messages SET timestamp=1795176002, content='Fix private task title feature' WHERE id=1`); err != nil {
				t.Fatal(err)
			}
		}
		if partialHermes {
			if _, err := live.Exec(`UPDATE messages SET timestamp='invalid synthetic timestamp' WHERE id=1`); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("OPENCODE_HOME", filepath.Join(home, "absent-opencode"))
	openCodeDir := filepath.Join(home, "opencode-data")
	t.Setenv("OPENCODE_DATA_DIR", openCodeDir)
	var openCodeDB *sql.DB
	if withOpenCode {
		if err := os.MkdirAll(openCodeDir, 0700); err != nil {
			t.Fatal(err)
		}
		openCodeDB, err = sql.Open("sqlite", filepath.Join(openCodeDir, "opencode.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer openCodeDB.Close()
		for _, query := range []string{
			`CREATE TABLE session(id TEXT); CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT); CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);`,
			`PRAGMA journal_mode=WAL`,
			`INSERT INTO session VALUES('open-synthetic'); INSERT INTO message VALUES('native-user','open-synthetic',1795176002000,'{"role":"user"}'); INSERT INTO message VALUES('native-assistant','open-synthetic',1795176003000,'{"role":"assistant"}'); INSERT INTO part VALUES('native-part','native-user','open-synthetic','{"type":"text","text":"Fix private task title feature in foo"}',1795176002000); INSERT INTO part VALUES('private-assistant','native-assistant','open-synthetic','{"type":"text","text":"assistant private"}',1795176003000);`,
		} {
			if _, err := openCodeDB.Exec(query); err != nil {
				t.Fatal(err)
			}
		}
	}
	codexHome := filepath.Join(home, "codex-home")
	t.Setenv("CODEX_HOME", codexHome)
	if err := os.MkdirAll(filepath.Join(codexHome, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	if !missingConfig {
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = \"synthetic-model\"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	journal := filepath.Join(codexHome, "sessions", "synthetic.jsonl")
	body := `{"type":"session_meta","timestamp":"2026-11-20T00:00:00Z","payload":{"id":"synthetic","source":"cli","git":{"repository_url":"https://github.com/acme/foo.git"}}}` + "\n" + `{"type":"response_item","timestamp":"2026-11-20T00:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title in foo"}]}}` + "\n"
	if !withOpenCode || withHermes {
		if err := os.WriteFile(journal, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(home, "calls")
	script := fmt.Sprintf(`#!/bin/sh
printf x >> %q
python3 -c 'import json,sys; data=sys.stdin.read().split("SUPPLIED JSON DATA:\n",1)[1]; cases=json.loads(data)["cases"]; result={"results":[{"case_id":c["case_id"],"selected_task_ids":[],"confidence":"high","reason_code":"unrelated"} for c in cases]}; print(json.dumps({"type":"item.completed","item":{"type":"agent_message","text":json.dumps(result)}})); print(json.dumps({"type":"turn.completed","usage":{"input_tokens":23,"output_tokens":7}}))'
`, calls)
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	export := timeExport(t)
	if withOpenCode {
		recordPath := filepath.Join(export, "times", "2026-08", "tester.jsonl")
		recordBytes, err := os.ReadFile(recordPath)
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]any
		if err := json.Unmarshal(recordBytes, &record); err != nil {
			t.Fatal(err)
		}
		record["work_item"].(map[string]any)["title"] = "Private task title feature"
		recordBytes, err = json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recordPath, append(recordBytes, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	configBase, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	bridge := filepath.Join(configBase, "clockoli", "bridge")
	nonce := "0123456789abcdef0123456789abcdef"
	gen := filepath.Join(bridge, nonce)
	if err := os.MkdirAll(filepath.Join(gen, "times", "2026-08"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gen, ".clockoli"), 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, rel := range []string{"times/2026-08/tester.jsonl", ".clockoli/tasks.json"} {
		data, err := os.ReadFile(filepath.Join(export, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gen, filepath.FromSlash(rel)), data, 0600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		files[rel] = hex.EncodeToString(sum[:])
	}
	manifest, _ := json.Marshal(map[string]any{"version": 1, "nonce": nonce, "repository": map[string]any{"id": 42, "branch": "clockoli/users/7", "headSha": strings.Repeat("a", 40), "storageLogin": "tester"}, "actors": []any{map[string]any{"kind": "human", "id": "github:123", "name": "tester"}}, "files": files})
	manifest = append(manifest, '\n')
	if err := os.WriteFile(filepath.Join(bridge, nonce+".manifest.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(manifest)
	marker, _ := json.Marshal(map[string]any{"version": 1, "nonce": nonce, "manifestSha256": hex.EncodeToString(sum[:])})
	if err := os.WriteFile(filepath.Join(bridge, nonce+".complete.json"), append(marker, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	consent, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := attributionHistoryConsent(consent, true); err != nil || !ok {
		t.Fatal(err)
	}
	if err := attributionPrivateDefaults(consent); err != nil {
		t.Fatal(err)
	}
	if _, err := clockolitime.LoadDirectory(gen, "tester", clockolitime.Complete); err != nil {
		t.Fatalf("generation: %v", err)
	}
	transport, err := clockolitime.LoadTransport(bridge, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if transport.Directory != gen {
		t.Fatal("validated generation path missing")
	}
	if sealFailure {
		previous := selectedHermesState
		selectedHermesState = func(context.Context, string, []ai.LocalActivitySource, func(context.Context) ([]ai.LocalActivitySource, error)) (string, error) {
			return "", errAutomaticHermesSeal
		}
		defer func() { selectedHermesState = previous }()
	}
	for pass := 0; pass < 2; pass++ {
		request := []byte(`{"version":1,"nonce":"` + nonce + `"}` + "\n")
		if err := os.WriteFile(filepath.Join(bridge, "request.json"), request, 0600); err != nil {
			t.Fatal(err)
		}
		var out, diag bytes.Buffer
		code := Run([]string{"attribution", "sync"}, &out, &diag)
		expectedCalls := 1 - pass
		if changeText {
			expectedCalls = 1
		}
		wantState, wantCode := `"state":"complete"`, 0
		if partialHermes || sealFailure {
			wantState, wantCode = `"state":"partial"`, 1
		}
		if code != wantCode || !strings.Contains(out.String(), wantState) || !strings.Contains(out.String(), fmt.Sprintf(`"provider_calls":%d`, expectedCalls)) || partialHermes && !strings.Contains(out.String(), `"deferred_sources":2`) || sealFailure && !strings.Contains(out.String(), `"deferred_sources":1`) {
			var collected bytes.Buffer
			runPersistentCollect([]string{"collect"}, &collected, &diag)
			var report collectionReport
			_ = json.Unmarshal(collected.Bytes(), &report)
			t.Fatalf("pass=%d code=%d out=%q diag=%q harnesses=%+v", pass, code, out.String(), diag.String(), report.Harnesses)
		}
		if changeText && pass == 0 {
			if _, err := openCodeDB.Exec(`UPDATE part SET data='{"type":"text","text":"Fix private task title feature in foo changed"}' WHERE id='native-part'`); err != nil {
				t.Fatal(err)
			}
		}
	}
	if missingAfterReplay {
		if err := os.Remove(journal); err != nil {
			t.Fatal(err)
		}
		for pass := 0; pass < 2; pass++ {
			request := []byte(`{"version":1,"nonce":"` + nonce + `"}` + "\n")
			if err := os.WriteFile(filepath.Join(bridge, "request.json"), request, 0600); err != nil {
				t.Fatal(err)
			}
			var out, diag bytes.Buffer
			code := Run([]string{"attribution", "sync"}, &out, &diag)
			if code != 1 || !strings.Contains(out.String(), `"state":"partial"`) || !strings.Contains(out.String(), `"deferred_sources":1`) {
				t.Fatalf("persistent missing pass=%d code=%d output=%q diag=%q", pass, code, out.String(), diag.String())
			}
		}
	}
	if partialHermes {
		var collected bytes.Buffer
		var diag bytes.Buffer
		if runPersistentCollect([]string{"collect"}, &collected, &diag) != 0 {
			t.Fatal("synthetic collection unavailable")
		}
		var report collectionReport
		if json.Unmarshal(collected.Bytes(), &report) != nil {
			t.Fatal("synthetic collection report invalid")
		}
		selected, _, err := automaticSyncSelection(report)
		if err != nil {
			t.Fatal(err)
		}
		late := filepath.Join(codexHome, "sessions", "late.jsonl")
		if err := os.WriteFile(late, []byte(strings.Replace(body, `"synthetic"`, `"late-synthetic"`, 1)), 0600); err != nil {
			t.Fatal(err)
		}
		present, extra, err := automaticSelectedCursors(context.Background(), filepath.Dir(consent), report, selected)
		if err != nil || extra != 2 || len(present) != 2 {
			t.Fatal("late uncollected source blocked independently complete sources")
		}
		if err := os.Remove(late); err != nil {
			t.Fatal(err)
		}
		changed := strings.Replace(body, "foo", "bar", 1)
		if err := os.WriteFile(journal, []byte(changed), 0600); err != nil {
			t.Fatal(err)
		}
		allowed, excluded, err := automaticSelectedCursors(context.Background(), filepath.Dir(consent), report, selected)
		if err != nil || excluded != 2 || allowed["codex\x00"+journal] || len(allowed) != 1 {
			t.Fatal("changed source must be deferred without blocking another complete source")
		}
		if err := os.WriteFile(journal, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !withHermes {
		if _, err := os.Lstat(filepath.Join(filepath.Dir(consent), "empty-hermes.sqlite")); !os.IsNotExist(err) {
			t.Fatalf("absent Hermes created placeholder: %v", err)
		}
	}
	if withOpenCode {
		activityFiles, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "cache", "*", "port", "activity.sqlite"))
		wantArtifacts := 1
		if changeText {
			wantArtifacts = 2
		}
		if err != nil || len(activityFiles) != wantArtifacts {
			t.Fatalf("OpenCode activity artifact count=%d err=%v", len(activityFiles), err)
		}
		activity, err := sql.Open("sqlite", activityFiles[0])
		if err != nil {
			t.Fatal(err)
		}
		var nativeStatus, nativeTurn string
		err = activity.QueryRow(`SELECT native_status,coalesce(native_turn_alias,'') FROM activities WHERE agent='opencode'`).Scan(&nativeStatus, &nativeTurn)
		activity.Close()
		if err != nil || nativeStatus != "user_message_boundary_only" || nativeTurn != "" {
			t.Fatalf("OpenCode native join status=%q turn=%q err=%v", nativeStatus, nativeTurn, err)
		}
		if withHermes {
			activity, err := sql.Open("sqlite", activityFiles[0])
			if err != nil {
				t.Fatal(err)
			}
			defer activity.Close()
			for _, agent := range []string{"codex", "claude", "hermes", "opencode"} {
				var count, distinctEvents int
				if err := activity.QueryRow(`SELECT count(*),count(DISTINCT event_alias) FROM activities WHERE agent=?`, agent).Scan(&count, &distinctEvents); err != nil || count != 1 || distinctEvents != 1 {
					t.Fatalf("%s native activities=%d distinct events=%d err=%v", agent, count, distinctEvents, err)
				}
			}
			var total int
			if err := activity.QueryRow(`SELECT count(*) FROM activities`).Scan(&total); err != nil || total != 4 {
				t.Fatalf("combined native total=%d err=%v", total, err)
			}
			for _, agent := range []string{"claude", "opencode"} {
				var status string
				var turn sql.NullString
				if err := activity.QueryRow(`SELECT native_status,native_turn_alias FROM activities WHERE agent=?`, agent).Scan(&status, &turn); err != nil || turn.Valid || (agent == "claude" && status != "no_reliable_native_turn") || (agent == "opencode" && status != "user_message_boundary_only") {
					t.Fatalf("%s invented native turn: status=%q turn=%+v err=%v", agent, status, turn, err)
				}
			}
		}
	}
	if withHermes && !partialHermes && !sealFailure {
		sealed, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "hermes-*.sqlite"))
		if err != nil || len(sealed) != 1 {
			t.Fatal("sync did not publish exactly one sealed Hermes state")
		}
		if err := ai.CheckHermesSourceSealed(sealed[0]); err != nil {
			t.Fatal("sync published sidecars")
		}
		if _, err := os.Stat(filepath.Join(hermesHome, "state.db-wal")); err != nil {
			t.Fatal("live WAL was removed")
		}
	}
	if sealFailure {
		sealed, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "hermes-*.sqlite"))
		if err != nil || len(sealed) != 0 {
			t.Fatal("unsealable Hermes history was represented by a selected snapshot")
		}
	}
	wantCalls, wantUsage := "x", 1
	if changeText {
		wantCalls, wantUsage = "xx", 2
	}
	if data, err := os.ReadFile(calls); err != nil || string(data) != wantCalls {
		t.Fatalf("fake call count=%q err=%v", data, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(filepath.Dir(consent), "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if partialHermes {
		for _, agent := range []string{"codex", "claude"} {
			var complete int
			if err := db.QueryRow(`SELECT count(*) FROM sources WHERE harness=? AND status='complete'`, agent).Scan(&complete); err != nil || complete != 1 {
				t.Fatalf("%s complete sources=%d err=%v", agent, complete, err)
			}
		}
		var incomplete int
		if err := db.QueryRow(`SELECT count(*) FROM sources WHERE harness IN ('hermes','claude') AND status='partial'`).Scan(&incomplete); err != nil || incomplete != 2 {
			t.Fatalf("partial sources=%d err=%v", incomplete, err)
		}
	}
	var usage int
	model := "synthetic-model"
	if missingConfig {
		model = attributionprovider.CodexCLIDefaultModel
	}
	if err := db.QueryRow(`select count(*) from attribution_usage where model_id=?`, model).Scan(&usage); err != nil || usage != wantUsage {
		t.Fatalf("usage=%d err=%v", usage, err)
	}
	if withHermes && withOpenCode {
		var published int
		if err := db.QueryRow(`SELECT count(*) FROM reconciliation_publications`).Scan(&published); err != nil || published < 1 {
			t.Fatalf("normal publication missing: count=%d err=%v", published, err)
		}
		for _, agent := range []string{"codex", "claude", "hermes", "opencode"} {
			var sources, observations, publications int
			err := db.QueryRow(`SELECT count(DISTINCT s.source_id),count(DISTINCT o.id),count(DISTINCT p.evidence_id) FROM sources s LEFT JOIN observations o ON o.source_id=s.source_id LEFT JOIN reconciliation_publications p ON p.evidence_id=o.id WHERE s.harness=? AND s.status='complete'`, agent).Scan(&sources, &observations, &publications)
			if err != nil || sources < 1 || observations < 1 {
				t.Fatalf("%s collection sources=%d observations=%d publications=%d err=%v", agent, sources, observations, publications, err)
			}
		}
		// A broken discovered agent must not turn a replay into a complete subset.
		claudeJournal := filepath.Join(home, "claude", "projects", "synthetic", "session.jsonl")
		if err := os.WriteFile(claudeJournal, []byte("invalid jsonl\n"), 0600); err != nil {
			t.Fatal(err)
		}
		request := []byte(`{"version":1,"nonce":"` + nonce + `"}` + "\n")
		if err := os.WriteFile(filepath.Join(bridge, "request.json"), request, 0600); err != nil {
			t.Fatal(err)
		}
		var out, diag bytes.Buffer
		if code := Run([]string{"attribution", "sync"}, &out, &diag); code == 0 || !strings.Contains(out.String(), `"state":"partial"`) {
			t.Fatalf("failed Claude must be partial: code=%d out=%q diag=%q", code, out.String(), diag.String())
		}
		if data, err := os.ReadFile(calls); err != nil || string(data) != "x" {
			t.Fatalf("partial sync invoked provider: calls=%q err=%v", data, err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM attribution_usage WHERE model_id=?`, model).Scan(&usage); err != nil || usage != 1 {
			t.Fatalf("partial sync recorded usage=%d err=%v", usage, err)
		}
	}
}
