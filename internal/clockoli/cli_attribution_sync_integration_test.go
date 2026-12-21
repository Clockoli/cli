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
	"time"

	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestAutomaticSyncBridgeFakeCodexAndReplay(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, false, false, false, false, false)
}

func TestAutomaticActiveCatalogReplay(t *testing.T) {
	t.Setenv("CLOCKOLI_ATTRIBUTION_STRATEGY", "G")
	t.Setenv("CLOCKOLI_ACTIVE_EXCLUDE", "")
	TestAutomaticSyncGeneralLexicalPrivacyAndReplay(t)
}
func TestAutomaticSyncGeneralLexicalPrivacyAndReplay(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, false, false, false, false, false, false, false, false, false, false, true)
}

func TestAutomaticSyncCodexOnlyWithPartialPeerSources(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, true, false, true, false, true, false, false, false, false, false, true)
}

func TestAutomaticSyncCodexOnlyIncludesRecentBesideAgedSource(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, true, false, true, false, true, false, false, false, false, false, true, true)
}

func TestAutomaticSyncCodexChangesDuringInferenceCannotPublish(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, false, false, false, false, false, false, false, true)
}

func TestAutomaticSyncEmptyCohortCompletes32SourcesAndAppendReopens(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, false, false, false, false, false, false, true)
}

func TestAutomaticSyncIndexedHermesWALAndReplay(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, true, false, false, false, false, false, false, false, false, false, false, false, false, true)
}

func TestAutomaticSyncBridgeLiveHermesDeferredWithoutSeal(t *testing.T) {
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

func TestAutomaticSyncBridgeThreeAgentsWhileHermesDeferred(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, true, false, true, false, false, false, false)
}

func TestAutomaticSyncPersistentMissingSourceRemainsPartial(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, false, false, false, true, false)
}

func TestAutomaticSyncCompleteButUnsealableHermesDoesNotBlockCodex(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, true, false, false, false, false, false, true)
}

func TestAutomaticSyncVerifiedGraphCandidateOnly(t *testing.T) {
	testAutomaticSyncBridgeFakeCodexAndReplay(t, false, false, false, false, false, false, false, true)
}

func testAutomaticSyncBridgeFakeCodexAndReplay(t *testing.T, withHermes, missingConfig, withOpenCode, changeText, partialHermes, missingAfterReplay, sealFailure bool, options ...bool) {
	indexedHermes := len(options) > 6 && options[6]
	emptyCohort := len(options) > 1 && options[1]
	mutateDuringInference := len(options) > 2 && options[2]
	codexOnly := len(options) > 3 && options[3]
	agedCodex := len(options) > 4 && options[4]
	lexicalOnly := len(options) > 5 && options[5]
	if runtime.GOOS != "darwin" {
		t.Skip("macOS Codex adapter")
	}
	// Activity is recent even though the eligible tracked task is from August.
	// This tests the initial AI window without narrowing the task catalog.
	recent := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	recentISO := recent.Format(time.RFC3339)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "absent-claude"))
	if withHermes && (withOpenCode || partialHermes) {
		claudeRoot := filepath.Join(home, "claude")
		t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)
		claudeJournal := filepath.Join(claudeRoot, "projects", "synthetic", "session.jsonl")
		if err := os.MkdirAll(filepath.Dir(claudeJournal), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(claudeJournal, []byte(fmt.Sprintf(`{"type":"user","sessionId":"native-claude","timestamp":%q,"message":{"role":"user","content":"Fix private task title feature in acme/foo"}}`, recent.Add(4*time.Second).Format(time.RFC3339))+"\n"), 0600); err != nil {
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
		if indexedHermes {
			for _, q := range []string{
				"ALTER TABLE sessions ADD COLUMN last_activity_at REAL",
				"CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at))",
				"CREATE INDEX idx_messages_session ON messages(session_id,timestamp)",
				"UPDATE sessions SET last_activity_at=" + fmt.Sprint(recent.Unix()+5),
			} {
				if _, e := live.Exec(q); e != nil {
					t.Fatal(e)
				}
			}
		}
		if withOpenCode || indexedHermes {
			if _, err := live.Exec(`UPDATE sessions SET created_source='tui' WHERE id='synthetic'; UPDATE messages SET timestamp=?, content='Fix private task title feature in acme/foo' WHERE id=1`, recent.Add(2*time.Second).Unix()); err != nil {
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
			fmt.Sprintf(`INSERT INTO session VALUES('open-synthetic'); INSERT INTO message VALUES('native-user','open-synthetic',%d,'{"role":"user"}'); INSERT INTO message VALUES('native-assistant','open-synthetic',%d,'{"role":"assistant"}'); INSERT INTO part VALUES('native-part','native-user','open-synthetic','{"type":"text","text":"Fix private task title feature in acme/foo"}',%d); INSERT INTO part VALUES('private-assistant','native-assistant','open-synthetic','{"type":"text","text":"assistant private"}',%d);`, recent.Add(2*time.Second).UnixMilli(), recent.Add(3*time.Second).UnixMilli(), recent.Add(2*time.Second).UnixMilli(), recent.Add(3*time.Second).UnixMilli()),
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
	body := fmt.Sprintf(`{"type":"session_meta","timestamp":%q,"payload":{"id":"synthetic","source":"cli","git":{"repository_url":"https://github.com/acme/foo.git"}}}`, recentISO) + "\n" + fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title in foo"}]}}`, recent.Add(2*time.Second).Format(time.RFC3339)) + "\n"
	if lexicalOnly {
		body = fmt.Sprintf(`{"type":"session_meta","timestamp":%q,"payload":{"id":"synthetic","source":"cli","git":{"repository_url":"https://github.com/acme/foo.git"}}}`, recentISO) + "\n" + fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private title feature"}]}}`, recent.Add(2*time.Second).Format(time.RFC3339)) + "\n"

	}
	if emptyCohort {
		old := recent.Add(-20 * 24 * time.Hour).Format(time.RFC3339)
		body = fmt.Sprintf(`{"type":"session_meta","timestamp":%q,"payload":{"id":"synthetic","source":"cli"}}`, old) + "\n" + fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Synthetic historical task"}]}}`, old) + "\n"
		for i := 0; i < 30; i++ {
			other := filepath.Join(codexHome, "sessions", fmt.Sprintf("historical-%02d.jsonl", i))
			text := fmt.Sprintf(`{"type":"session_meta","timestamp":%q,"payload":{"id":"historical-%02d","source":"cli"}}`, old, i) + "\n" + fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Synthetic historical task"}]}}`, old) + "\n"
			if err := os.WriteFile(other, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		claudeRoot := filepath.Join(home, "claude")
		t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)
		if err := os.MkdirAll(filepath.Join(claudeRoot, "projects", "synthetic"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(claudeRoot, "projects", "synthetic", "historical.jsonl"), []byte(fmt.Sprintf(`{"type":"user","sessionId":"historical-claude","timestamp":%q,"message":{"role":"user","content":"Synthetic historical task"}}`, old)+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if (!withOpenCode || withHermes) && !indexedHermes {
		if err := os.WriteFile(journal, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	newest := filepath.Join(codexHome, "sessions", "newest.jsonl")
	if agedCodex {
		// The first source imports the catalog without offering a case.
		// The next source must still reach inference in this same pass.
		neutral := strings.NewReplacer("synthetic", "neutral", "acme/foo", "other/repo", "Fix private task title in foo", "Check shipping labels").Replace(body)
		if err := os.WriteFile(newest, []byte(neutral), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(journal, recent, recent); err != nil {
			t.Fatal(err)
		}
		old := recent.Add(-30 * 24 * time.Hour)
		other := filepath.Join(codexHome, "sessions", "aged.jsonl")
		text := fmt.Sprintf(`{"type":"session_meta","timestamp":%q,"payload":{"id":"aged-synthetic","source":"cli"}}`, old.Format(time.RFC3339)) + "\n" + fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Historical synthetic request"}]}}`, old.Add(time.Second).Format(time.RFC3339)) + "\n"
		if err := os.WriteFile(other, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(other, old, old); err != nil {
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
	if mutateDuringInference {
		script = strings.Replace(script, "python3 -c", fmt.Sprintf("printf '\\n' >> %q\npython3 -c", journal), 1)
	}
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	export := timeExport(t)
	if lexicalOnly {
		month := filepath.Join(export, "times", "2026-08", "tester.jsonl")
		data, err := os.ReadFile(month)
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(data), &record); err != nil {
			t.Fatal(err)
		}
		record["work_item"].(map[string]any)["title"] = "Private title feature"
		data, err = json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(month, append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if withOpenCode || indexedHermes {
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
	if len(options) != 0 && options[0] {
		month := filepath.Join(export, "times", "2026-08", "tester.jsonl")
		first, err := os.ReadFile(month)
		if err != nil {
			t.Fatal(err)
		}
		var second map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(first), &second); err != nil {
			t.Fatal(err)
		}
		const pr = "https://github.com/acme/foo/pull/124"
		second["id"] = "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
		second["work_item"] = map[string]any{"kind": "github_pr", "id": "url:" + pr, "url": pr, "title": "Review private task title"}
		second["activity"] = map[string]any{"state": "completed", "started_at": "2026-08-26T09:45:00.000Z", "ended_at": "2026-08-26T10:15:00.000Z", "local_date": "2026-08-26", "timezone": "Europe/Berlin"}
		encoded, err := json.Marshal(second)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(month, append(first, append(encoded, '\n')...), 0600); err != nil {
			t.Fatal(err)
		}
		index, _ := json.Marshal(map[string]any{"version": 1, "storageLogin": "tester", "tasks": map[string]any{syntheticTimeURL: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{syntheticTimeID}}, pr: map[string]any{"totalSeconds": 1800, "sessionCount": 1, "recordIds": []string{second["id"].(string)}}}})
		if err := os.WriteFile(filepath.Join(export, ".clockoli", "tasks.json"), index, 0600); err != nil {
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
	monthName := "2026-08"
	at := recent.Truncate(24 * time.Hour).Add(-12 * time.Hour)
	if lexicalOnly && automaticAlgorithm() == activePolicy {
		monthName = at.Format("2006-01")
	}
	if err := os.MkdirAll(filepath.Join(gen, "times", monthName), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gen, ".clockoli"), 0700); err != nil {
		t.Fatal(err)
	}
	if len(options) != 0 && options[0] {
		const pr = "https://github.com/acme/foo/pull/124"
		metadata := `{"version":1,"nodes":[{"url":"` + syntheticTimeURL + `","body_excerpt":"Synthetic task body","metadata_retrieved_at_utc":"2026-08-27T00:00:00Z"}],"edges":[{"from":"` + pr + `","to":"` + syntheticTimeURL + `","kind":"closes","first_known_at":"2026-08-26T00:00:00Z","source":"github","verified":true}]}` + "\n"
		if err := os.WriteFile(filepath.Join(export, ".clockoli", "attribution-relationships.json"), []byte(metadata), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{}
	rels := []string{"times/2026-08/tester.jsonl", ".clockoli/tasks.json"}
	if len(options) != 0 && options[0] {
		rels = append(rels, ".clockoli/attribution-relationships.json")
	}
	for _, rel := range rels {
		data, err := os.ReadFile(filepath.Join(export, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if lexicalOnly && automaticAlgorithm() == activePolicy && strings.HasPrefix(rel, "times/") {

			rel = "times/" + at.Format("2006-01") + "/tester.jsonl"
			if err := os.MkdirAll(filepath.Dir(filepath.Join(gen, rel)), 0700); err != nil {
				t.Fatal(err)
			}
			data = []byte(strings.NewReplacer("2026-08-26T08:15:00.000Z", at.Format("2006-01-02T15:04:05.000Z"), "2026-08-26T09:42:00.000Z", at.Add(87*time.Minute).Format("2006-01-02T15:04:05.000Z"), "2026-08-26", at.Format("2006-01-02"), "Europe/Berlin", "UTC").Replace(string(data)))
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
	// The normal path must never invoke the legacy whole-database seal;
	// present Hermes history remains a visible deferred source instead.
	for pass := 0; pass < 2; pass++ {
		request := []byte(`{"version":1,"nonce":"` + nonce + `"}` + "\n")
		if err := os.WriteFile(filepath.Join(bridge, "request.json"), request, 0600); err != nil {
			t.Fatal(err)
		}
		var out, diag bytes.Buffer
		// These fixtures exercise compatibility of the historical MVP ledger
		// and provider protocol. Ordinary sync now uses session matching, so
		// invoke the retained legacy diagnostic path explicitly here.
		var collected bytes.Buffer
		if code := runPersistentCollect([]string{"collect"}, &collected, &diag); code != 0 {
			t.Fatalf("legacy fixture collection: %d %s", code, diag.String())
		}
		var inventory collectionReport
		if err := json.Unmarshal(collected.Bytes(), &inventory); err != nil {
			t.Fatal(err)
		}
		selected, deferred, err := automaticSyncSelectionForAgents(inventory, codexOnly)
		if err != nil {
			t.Fatal(err)
		}
		code := runAutomaticAttributionSyncSelected(transport, consent, inventory, selected, deferred, &out, &diag)
		if indexedHermes {
			if code != 0 || !strings.Contains(out.String(), fmt.Sprintf(`"provider_calls":%d`, 1-pass)) {
				t.Fatalf("indexed Hermes pass=%d code=%d %s %s", pass, code, out.String(), diag.String())
			}
			read, e := sql.Open("sqlite", filepath.Join(filepath.Dir(consent), "activity.sqlite"))
			if e != nil {
				t.Fatal(e)
			}
			var count int
			e = read.QueryRow(`SELECT count(*) FROM reconciliation_publications p JOIN observations o ON o.id=p.evidence_id JOIN sources s ON s.source_id=o.source_id WHERE s.harness='hermes'`).Scan(&count)
			read.Close()
			if e != nil || count != 1 {
				t.Fatalf("Hermes decision count %d: %v", count, e)
			}
			if pass == 1 {
				return
			}
			continue
		}
		if mutateDuringInference {
			if code != 1 || !strings.Contains(out.String(), `"state":"partial"`) || !strings.Contains(out.String(), `"provider_calls":1`) {
				t.Fatalf("changed during inference: code=%d out=%q diag=%q", code, out.String(), diag.String())
			}
			read, err := sql.Open("sqlite", filepath.Join(filepath.Dir(consent), "activity.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			var usage, publications int
			err = read.QueryRow(`SELECT count(*) FROM attribution_usage`).Scan(&usage)
			if err == nil {
				err = read.QueryRow(`SELECT count(*) FROM reconciliation_publications`).Scan(&publications)
			}
			read.Close()
			if err != nil || usage != 1 || publications != 0 {
				t.Fatalf("changed Codex published stale decisions or lost usage: usage=%d publications=%d err=%v", usage, publications, err)
			}
			break
		}
		expectedCalls := 1 - pass
		if emptyCohort {
			expectedCalls = 0
		}
		if changeText {
			expectedCalls = 1
		}
		wantState, wantCode := `"state":"complete"`, 0
		if withHermes {
			wantState, wantCode = `"state":"partial"`, 1
		}
		if code != wantCode || !strings.Contains(out.String(), wantState) || !strings.Contains(out.String(), fmt.Sprintf(`"provider_calls":%d`, expectedCalls)) || partialHermes && !codexOnly && strings.Contains(out.String(), `"deferred_sources":`) || withHermes && !partialHermes && !strings.Contains(out.String(), `"deferred_sources":1`) {
			var collected bytes.Buffer
			runPersistentCollect([]string{"collect"}, &collected, &diag)
			var report collectionReport
			_ = json.Unmarshal(collected.Bytes(), &report)
			t.Fatalf("pass=%d code=%d out=%q diag=%q harnesses=%+v", pass, code, out.String(), diag.String(), report.Harnesses)
		}
		if lexicalOnly && pass == 0 {
			wires, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "cache", "*", "port", "batch", "provider-wire-stdin.txt"))
			if err != nil || len(wires) != 1 {
				t.Fatalf("normal provider wire count=%d err=%v", len(wires), err)
			}
			wire, err := os.ReadFile(wires[0])
			if err != nil || !bytes.Contains(wire, []byte("Private title feature")) || bytes.Contains(wire, []byte("https://github.com/acme/foo")) || bytes.Contains(wire, []byte(`"description_excerpt"`)) || bytes.Contains(wire, []byte(`"url"`)) {
				t.Fatalf("normal provider wire did not minimize task metadata: %v", err)
			}
			drafts, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "cache", "*", "port", "batch", "provider-input-draft-v4.json"))
			if err != nil || len(drafts) != 1 {
				t.Fatalf("private decision draft count=%d err=%v", len(drafts), err)
			}
			local, err := os.ReadFile(drafts[0])
			if err != nil || !bytes.Contains(local, []byte("https://github.com/acme/foo")) {
				t.Fatalf("local decision draft lost canonical task URL: %v", err)
			}
		}
		if codexOnly && pass == 0 {
			maps, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "source-map-*.json"))
			wantMaps := 1
			if agedCodex {
				wantMaps++
			}
			if err != nil || len(maps) != wantMaps {
				t.Fatalf("Codex-only source map missing: count=%d err=%v", len(maps), err)
			}
			seen := map[string]bool{}
			for _, sourceMap := range maps {
				selected, err := os.ReadFile(sourceMap)
				if err != nil {
					t.Fatal(err)
				}
				var inventory map[string]struct {
					Agent      string `json:"agent"`
					SourcePath string `json:"source_path"`
				}
				if err := json.Unmarshal(selected, &inventory); err != nil || len(inventory) != 1 {
					t.Fatalf("Codex-only source inventory invalid: count=%d err=%v", len(inventory), err)
				}
				for _, entry := range inventory {
					if entry.Agent != "codex" {
						t.Fatal("peer source entered Codex-only publication")
					}
					seen[entry.SourcePath] = true
				}
			}
			if !seen[journal] || agedCodex && !seen[newest] {
				t.Fatal("expected both recent Codex sources ahead of aged source")
			}
			wantDeferred := 4
			if agedCodex {
				wantDeferred++ // the unselected historical source remains available
			}
			if !strings.Contains(out.String(), `"provider_cases":1`) || !strings.Contains(out.String(), `"published_decisions":1`) || !strings.Contains(out.String(), fmt.Sprintf(`"deferred_sources":%d`, wantDeferred)) {
				t.Fatalf("Codex-only publication accounting missing: %q", out.String())
			}
		}
		if emptyCohort && pass == 0 {
			markers, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "matching-progress", "*.done"))
			if err != nil || len(markers) != 32 {
				t.Fatalf("expected 32 context-bound completions, got %d: %v", len(markers), err)
			}
			f, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString(fmt.Sprintf(`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title in foo"}]}}`, recent.Add(3*time.Second).Format(time.RFC3339)) + "\n")
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if emptyCohort && pass == 1 {
			markers, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "matching-progress", "*.done"))
			if err != nil || len(markers) != 33 {
				t.Fatalf("append did not invalidate old completion identity: %d %v", len(markers), err)
			}
		}
		if len(options) != 0 && options[0] {
			graphs, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "graph-*.json"))
			if err != nil || len(graphs) != 1 {
				t.Fatalf("automatic relationship graph not selected: %v %v", graphs, err)
			}
			data, err := os.ReadFile(graphs[0])
			if err != nil || !bytes.Contains(data, []byte(`"kind":"closes"`)) || !bytes.Contains(data, []byte(`"body_excerpt":"Synthetic task body"`)) {
				t.Fatalf("verified graph missing from normal sync: %v", err)
			}
			wires, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "cache", "*", "port", "batch", "provider-input-draft-v4.json"))
			if err != nil || len(wires) != 1 {
				t.Fatalf("normal sync wire unavailable: %v %v", wires, err)
			}
			wire, err := os.ReadFile(wires[0])
			if err != nil || !bytes.Contains(wire, []byte(`"kind":"closes"`)) || !bytes.Contains(wire, []byte(`"description_excerpt":"Synthetic task body"`)) {
				t.Fatalf("verified relationship not offered as candidate context: %v", err)
			}
		}
		if changeText && pass == 0 {
			if _, err := openCodeDB.Exec(`UPDATE part SET data='{"type":"text","text":"Fix private task title feature in acme/foo changed"}' WHERE id='native-part'`); err != nil {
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
			var collected bytes.Buffer
			if code := runPersistentCollect([]string{"collect"}, &collected, &diag); code != 0 {
				t.Fatalf("legacy missing-source collection: %d", code)
			}
			var inventory collectionReport
			if err := json.Unmarshal(collected.Bytes(), &inventory); err != nil {
				t.Fatal(err)
			}
			selected, deferred, err := automaticSyncSelection(inventory)
			if err != nil {
				t.Fatal(err)
			}
			if missing, err := automaticPersistentMissingSources(context.Background(), filepath.Dir(consent)); err != nil {
				t.Fatal(err)
			} else if missing > deferred {
				deferred = missing
			}
			code := runAutomaticAttributionSyncSelected(transport, consent, inventory, selected, deferred, &out, &diag)
			if code != 1 || !strings.Contains(out.String(), `"state":"partial"`) || !strings.Contains(out.String(), `"deferred_sources":1`) {
				t.Fatalf("persistent missing pass=%d code=%d output=%q diag=%q", pass, code, out.String(), diag.String())
			}
		}
	}
	if partialHermes && !codexOnly {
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
	if withOpenCode && !codexOnly {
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
			for _, agent := range []string{"codex", "claude", "opencode"} {
				var count, distinctEvents int
				if err := activity.QueryRow(`SELECT count(*),count(DISTINCT event_alias) FROM activities WHERE agent=?`, agent).Scan(&count, &distinctEvents); err != nil || count != 1 || distinctEvents != 1 {
					t.Fatalf("%s native activities=%d distinct events=%d err=%v", agent, count, distinctEvents, err)
				}
			}
			var total int
			if err := activity.QueryRow(`SELECT count(*) FROM activities`).Scan(&total); err != nil || total != 3 {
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
		if err != nil || len(sealed) != 0 {
			t.Fatal("normal sync unexpectedly sealed the Hermes database")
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
	if emptyCohort {
		if _, err := os.Stat(calls); !os.IsNotExist(err) {
			t.Fatalf("empty cohort invoked provider: %v", err)
		}
		db, err := sql.Open("sqlite", filepath.Join(filepath.Dir(consent), "activity.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var complete int
		if err := db.QueryRow(`SELECT count(*) FROM sources WHERE status='complete' AND harness IN ('codex','claude')`).Scan(&complete); err != nil || complete != 32 {
			t.Fatalf("complete collected sources=%d: %v", complete, err)
		}
		return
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
			wantComplete := 1
			if agent == "codex" && agedCodex {
				wantComplete = 3
			}
			if err := db.QueryRow(`SELECT count(*) FROM sources WHERE harness=? AND status='complete'`, agent).Scan(&complete); err != nil || complete != wantComplete {
				t.Fatalf("%s complete sources=%d err=%v", agent, complete, err)
			}
		}
		var incomplete int
		// Unsupported Hermes schema failed before the first durable page.
		// The malformed Claude journal has a persisted partial cursor.
		wantIncomplete := 1
		if err := db.QueryRow(`SELECT count(*) FROM sources WHERE harness IN ('hermes','claude') AND status='partial'`).Scan(&incomplete); err != nil || incomplete != wantIncomplete {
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
	if codexOnly {
		var codexPublished, otherPublished int
		if err := db.QueryRow(`SELECT count(*) FROM reconciliation_publications p JOIN observations o ON o.id=p.evidence_id JOIN sources s ON s.source_id=o.source_id WHERE s.harness='codex'`).Scan(&codexPublished); err != nil || codexPublished != 1 {
			t.Fatalf("Codex-only publication count=%d err=%v", codexPublished, err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM reconciliation_publications p JOIN observations o ON o.id=p.evidence_id JOIN sources s ON s.source_id=o.source_id WHERE s.harness!='codex'`).Scan(&otherPublished); err != nil || otherPublished != 0 {
			t.Fatalf("deferred peers published=%d err=%v", otherPublished, err)
		}
	}
	if withHermes && withOpenCode && !codexOnly {
		var published int
		if err := db.QueryRow(`SELECT count(*) FROM reconciliation_publications`).Scan(&published); err != nil || published < 1 {
			t.Fatalf("normal publication missing: count=%d err=%v", published, err)
		}
		for _, agent := range []string{"codex", "claude", "opencode"} {
			var sources, observations, publications int
			err := db.QueryRow(`SELECT count(DISTINCT s.source_id),count(DISTINCT o.id),count(DISTINCT p.evidence_id) FROM sources s LEFT JOIN observations o ON o.source_id=s.source_id LEFT JOIN reconciliation_publications p ON p.evidence_id=o.id WHERE s.harness=? AND s.status='complete'`, agent).Scan(&sources, &observations, &publications)
			if err != nil || sources < 1 || observations < 1 {
				t.Fatalf("%s collection sources=%d observations=%d publications=%d err=%v", agent, sources, observations, publications, err)
			}
		}
		var hermesPublications int
		if err := db.QueryRow(`SELECT count(*) FROM reconciliation_publications p JOIN observations o ON o.id=p.evidence_id JOIN sources s ON s.source_id=o.source_id WHERE s.harness='hermes'`).Scan(&hermesPublications); err != nil || hermesPublications != 0 {
			t.Fatalf("deferred Hermes must not publish matching decisions: count=%d err=%v", hermesPublications, err)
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
		var collected bytes.Buffer
		if code := runPersistentCollect([]string{"collect"}, &collected, &diag); code != 0 {
			t.Fatalf("legacy partial-source collection: %d", code)
		}
		var inventory collectionReport
		if err := json.Unmarshal(collected.Bytes(), &inventory); err != nil {
			t.Fatal(err)
		}
		selected, deferred, err := automaticSyncSelection(inventory)
		if err != nil {
			t.Fatal(err)
		}
		if code := runAutomaticAttributionSyncSelected(transport, consent, inventory, selected, deferred, &out, &diag); code == 0 || !strings.Contains(out.String(), `"state":"partial"`) {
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
