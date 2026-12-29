package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
)

// Exercise the ordinary sync entry point, including collector and bridge,
// with a local runner. No Codex executable or external provider is involved.
func TestOrdinarySyncUsesSessionMatchingAndRestart(t *testing.T) {
	testOrdinarySyncWithProviderFailure(t, false)
}

func TestOrdinarySyncResumesAfterCodexLogin(t *testing.T) {
	testOrdinarySyncWithProviderFailure(t, true)
}

type loginAwareStrategyRunner struct {
	*inertStrategyRunner
	login  ap.LoginStatus
	probes int
}

func (r *loginAwareStrategyRunner) LoginStatus(context.Context) ap.LoginStatus {
	r.probes++
	return r.login
}

func testOrdinarySyncWithProviderFailure(t *testing.T, authentication bool) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "absent-codex"))
	t.Setenv("HERMES_HOME", filepath.Join(home, "absent-hermes"))
	t.Setenv("OPENCODE_HOME", filepath.Join(home, "absent-opencode"))
	claude := filepath.Join(home, "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	consent, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := attributionHistoryConsent(consent, true); err != nil || !ok {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-15 * time.Minute).Truncate(time.Second)
	end := start.Add(2 * time.Minute)
	journal := filepath.Join(claude, "projects", "fixture", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(journal), 0700); err != nil {
		t.Fatal(err)
	}
	user := `{"type":"user","uuid":"u","sessionId":"native-fixture","timestamp":"` + start.Format(time.RFC3339) + `","message":{"role":"user","content":"Fix the private task title"}}` + "\n"
	assistant := `{"type":"assistant","uuid":"a","parentUuid":"u","sessionId":"native-fixture","timestamp":"` + end.Format(time.RFC3339) + `","message":{"id":"response","model":"claude-opus-4","role":"assistant","stop_reason":"end_turn","usage":{"input_tokens":12,"cache_read_input_tokens":3,"output_tokens":5}}}` + "\n"
	if err := os.WriteFile(journal, []byte(user+assistant), 0600); err != nil {
		t.Fatal(err)
	}

	export := timeExport(t)
	entry, err := os.ReadFile(filepath.Join(export, "times", "2026-08", "tester.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(entry), &record); err != nil {
		t.Fatal(err)
	}
	activity := record["activity"].(map[string]any)
	activity["started_at"] = start.Add(-time.Hour).Format("2006-01-02T15:04:05.000Z")
	activity["ended_at"] = end.Add(time.Minute).Format("2006-01-02T15:04:05.000Z")
	activity["local_date"] = start.Add(-time.Hour).Format("2006-01-02")
	activity["timezone"] = "UTC"
	record["created_at"] = end.Add(time.Minute).Format("2006-01-02T15:04:05.000Z")
	record["updated_at"] = record["created_at"]
	entry, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	entry = append(entry, '\n')
	index, err := os.ReadFile(filepath.Join(export, ".clockoli", "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var taskIndex map[string]any
	if err := json.Unmarshal(index, &taskIndex); err != nil {
		t.Fatal(err)
	}
	taskIndex["tasks"].(map[string]any)[syntheticTimeURL].(map[string]any)["totalSeconds"] = end.Add(time.Minute).Sub(start.Add(-time.Hour)).Seconds()
	index, err = json.Marshal(taskIndex)
	if err != nil {
		t.Fatal(err)
	}
	bridge := filepath.Join(home, "config", "clockoli", "bridge")
	t.Setenv("CLOCKOLI_BRIDGE_DIR", bridge)
	nonce := strings.Repeat("b", 32)
	month := start.Add(-time.Hour).Format("2006-01")
	rows := "times/" + month + "/tester.jsonl"
	files := map[string][]byte{rows: entry, ".clockoli/tasks.json": index}
	hashes := map[string]string{}
	for name, raw := range files {
		path := filepath.Join(bridge, nonce, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		hashes[name] = sumD(raw)
	}
	manifest, err := json.Marshal(map[string]any{"version": 1, "nonce": nonce,
		"repository": map[string]any{"id": 42, "branch": "clockoli/users/7", "headSha": strings.Repeat("a", 40), "storageLogin": "tester"},
		"actors":     []any{map[string]any{"kind": "human", "id": "github:123", "name": "tester"}}, "files": hashes})
	if err != nil {
		t.Fatal(err)
	}
	manifest = append(manifest, '\n')
	marker, _ := json.Marshal(map[string]any{"version": 1, "nonce": nonce, "manifestSha256": sumD(manifest)})
	for name, raw := range map[string][]byte{nonce + ".manifest.json": manifest, nonce + ".complete.json": append(marker, '\n'), "request.json": []byte(`{"version":1,"nonce":"` + nonce + `"}` + "\n")} {
		if err := os.WriteFile(filepath.Join(bridge, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := clockolitime.LoadTransport(bridge, nonce); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-attributionCacheMaxAge - time.Hour)
	cache := filepath.Join(filepath.Dir(consent), "cache")
	expired := filepath.Join(cache, strings.Repeat("a", 32))
	cacheTestFile(t, filepath.Join(expired, "manifest.json"), "regenerable", old)
	if err := os.Chtimes(expired, old, old); err != nil {
		t.Fatal(err)
	}
	preserved := filepath.Join(cache, strings.Repeat("b", 32), "port", "batch", "validated-results.json")
	cacheTestFile(t, preserved, "legacy receipt", old)
	runner := &loginAwareStrategyRunner{inertStrategyRunner: &inertStrategyRunner{}}
	provider := func() (string, ap.StructuredRunner, error) { return "synthetic-model", runner, nil }
	var out, diag bytes.Buffer
	// Three absent agents make the overall collection partial, while the
	// available Claude instruction must still publish its verified resources.
	if code := runSyncPassWithProvider(nil, &out, &diag, nil, provider); code != 1 || runner.calls != 1 {
		t.Fatalf("ordinary manual sync: code=%d calls=%d out=%s diag=%s", code, runner.calls, out.String(), diag.String())
	}
	if _, err := os.Stat(expired); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary sync failed to reclaim expired cache: %v", err)
	}
	if b, err := os.ReadFile(preserved); err != nil || string(b) != "legacy receipt" {
		t.Fatalf("ordinary sync changed an existing receipt: %v", err)
	}
	if graphs, err := filepath.Glob(filepath.Join(filepath.Dir(consent), "graph-*.json")); err != nil || len(graphs) != 0 {
		t.Fatalf("ordinary matching left a redundant catalog graph: %d %v", len(graphs), err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"session"`)) || bytes.Contains(out.Bytes(), []byte(`"strategy-d"`)) {
		t.Fatalf("ordinary status exposed algorithm or missed session matching: %s", out.String())
	}
	calendar, err := os.ReadFile(filepath.Join(bridge, clockolitime.CalendarFile))
	if err != nil || !bytes.Contains(calendar, []byte(`"tokens":20`)) {
		t.Fatalf("ordinary calendar resources: %v %s", err, calendar)
	}
	// A due background wake after process restart reuses the same decision.
	for i := 0; i < 2; i++ {
		if err := os.WriteFile(filepath.Join(bridge, "request.json"), []byte(`{"version":1,"nonce":"`+nonce+`"}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		diag.Reset()
		d := &dailyRun{root: filepath.Dir(consent), interval: 30 * time.Minute, contextDepth: 2, reviewAfter: 72 * time.Hour}
		if code := runSyncPassWithProvider(nil, &out, &diag, d, provider); code != 0 || runner.calls != 1 {
			t.Fatalf("background replay %d: code=%d calls=%d out=%s diag=%s", i, code, runner.calls, out.String(), diag.String())
		}
	}
	newUser := `{"type":"user","uuid":"u2","parentUuid":"a","sessionId":"native-fixture","timestamp":"` + end.Add(time.Minute).Format(time.RFC3339) + `","message":{"role":"user","content":"Continue fixing the title"}}` + "\n"
	f, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(newUser); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bridge, "request.json"), []byte(`{"version":1,"nonce":"`+nonce+`"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if authentication {
		nextWake := func() *dailyRun {
			return &dailyRun{root: filepath.Dir(consent), interval: 30 * time.Minute, contextDepth: 2, reviewAfter: 72 * time.Hour}
		}
		wake := func(d *dailyRun) int {
			t.Helper()
			if err := os.WriteFile(filepath.Join(bridge, "request.json"), []byte(`{"version":1,"nonce":"`+nonce+`"}`+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			out.Reset()
			diag.Reset()
			return runSyncPassWithProvider(nil, &out, &diag, d, provider)
		}
		d := nextWake()
		if err := d.read(); err != nil {
			t.Fatal(err)
		}
		d.Retry = true
		if err := d.persistLocal(); err != nil {
			t.Fatal(err)
		}
		runner.fail = ap.ErrAuthenticationRejected
		if code := wake(d); code != 1 || runner.calls != 2 || d.ProviderState != providerAuthRequired {
			t.Fatalf("login rejection: code=%d calls=%d state=%s: %s %s", code, runner.calls, d.ProviderState, &out, &diag)
		}
		// Codex can report a cached login even though execution rejected it.
		runner.login = ap.LoginSignedIn
		for i := 0; i < 3; i++ {
			d = nextWake()
			if code := wake(d); code != 0 || runner.calls != 2 || runner.probes != i+1 || d.ProviderState != providerAuthRequired || d.Phase != "collected" {
				t.Fatalf("blocked wake: code=%d calls=%d probes=%d state=%s phase=%s", code, runner.calls, runner.probes, d.ProviderState, d.Phase)
			}
		}

		// Simulate the next eligible scheduled retry. A second confirmed
		// rejection must restart the cooldown, including after a restart.
		d.AuthRetryAfter = time.Now().Add(-time.Second).UnixMilli()
		if err := d.persistLocal(); err != nil {
			t.Fatal(err)
		}
		if code := wake(nextWake()); code != 1 || runner.calls != 3 || runner.probes != 4 {
			t.Fatalf("eligible stale login: code=%d calls=%d probes=%d", code, runner.calls, runner.probes)
		}
		d = nextWake()
		if code := wake(d); code != 0 || runner.calls != 3 || runner.probes != 5 || d.AuthRetryAfter <= time.Now().UnixMilli() {
			t.Fatalf("cooldown was not restored: code=%d calls=%d probes=%d retry=%d", code, runner.calls, runner.probes, d.AuthRetryAfter)
		}

		// A signed-out then signed-in transition is sufficient to resume
		// on the next wake without waiting out the stale-status cooldown.
		runner.login = ap.LoginSignedOut
		if code := wake(nextWake()); code != 0 || runner.calls != 3 || runner.probes != 6 {
			t.Fatalf("signed-out wake: code=%d calls=%d probes=%d", code, runner.calls, runner.probes)
		}
		runner.login = ap.LoginSignedIn
		runner.fail = nil
		d = nextWake()
		if code := wake(d); code != 0 || runner.calls != 4 || runner.probes != 7 || d.ProviderState != "responded" || d.Published != 1 {
			t.Fatalf("post-login wake: code=%d calls=%d probes=%d state=%s published=%d: %s %s", code, runner.calls, runner.probes, d.ProviderState, d.Published, &out, &diag)
		}
		if code := wake(nextWake()); code != 0 || runner.calls != 4 || runner.probes != 7 {
			t.Fatalf("settled wake: code=%d calls=%d probes=%d", code, runner.calls, runner.probes)
		}
		if calendar, err = os.ReadFile(filepath.Join(bridge, clockolitime.CalendarFile)); err != nil || !bytes.Contains(calendar, []byte(`"tokens":20`)) {
			t.Fatalf("recovery lost established resources: %v %s", err, calendar)
		}
		return
	}
	failing := &inertStrategyRunner{fail: errors.New("inert provider failure")}
	out.Reset()
	diag.Reset()
	if code := runSyncPassWithProvider(nil, &out, &diag, nil, func() (string, ap.StructuredRunner, error) {
		return "synthetic-model", failing, nil
	}); code != 1 || failing.calls != 1 || !bytes.Contains(out.Bytes(), []byte(`"semantic_pass_failed"`)) {
		t.Fatalf("semantic failure fell through: code=%d calls=%d out=%s diag=%s", code, failing.calls, out.String(), diag.String())
	}
	calendar, err = os.ReadFile(filepath.Join(bridge, clockolitime.CalendarFile))
	if err != nil || !bytes.Contains(calendar, []byte(`"tokens":20`)) {
		t.Fatalf("provider failure lost established resources: %v %s", err, calendar)
	}
}
