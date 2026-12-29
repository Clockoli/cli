package clockoli

import (
	"bytes"
	"encoding/json"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestDeferOnlySelectedCompleteHermesSources(t *testing.T) {
	sources := []ai.LocalActivitySource{{Harness: "hermes", Path: "first"}, {Harness: "hermes", Path: "second"}}
	allowed := map[string]bool{"hermes\x00first": true, "codex\x00other": true}
	if deferred := deferSelectedHermes(allowed, sources); deferred != 1 || allowed["hermes\x00first"] || !allowed["codex\x00other"] {
		t.Fatalf("deferred=%d selected=%v", deferred, allowed)
	}
	if deferred := deferSelectedHermes(nil, sources); deferred != 2 {
		t.Fatalf("unfiltered Hermes sources deferred=%d", deferred)
	}
}

func TestAutomaticMatchingProgressScopeBindsPolicy(t *testing.T) {
	scope := automaticMatchingProgressScope(clockolitime.TransportSnapshot{}, attributionRunFlags{}, "codex", "model")
	if len(scope) < 2 || scope[len(scope)-2] != generalLexicalAlgorithmVersion || scope[len(scope)-1] != portPromptVersion {
		t.Fatal("matching completion ignores the publication algorithm or prompt version")
	}
}

func TestAutomaticMatchingProgressScopeDoesNotChurnOnDayBoundary(t *testing.T) {
	window := attributionRunFlags{}
	window.prepare.CohortStartUTC = "2026-12-03T12:00:00Z"
	window.prepare.CutoffUTC = "2026-12-11T00:00:00Z"
	before := automaticMatchingProgressScope(clockolitime.TransportSnapshot{}, window, "codex", "model")
	window.prepare.CutoffUTC = "2026-12-12T00:00:00Z"
	after := automaticMatchingProgressScope(clockolitime.TransportSnapshot{}, window, "codex", "model")
	if !reflect.DeepEqual(before, after) {
		t.Fatal("a day boundary invalidated unchanged completed activity")
	}
	window.prepare.CohortStartUTC = "2026-12-02T12:00:00Z"
	if reflect.DeepEqual(before, automaticMatchingProgressScope(clockolitime.TransportSnapshot{}, window, "codex", "model")) {
		t.Fatal("a changed durable lower bound did not invalidate matching progress")
	}
}

func TestAutomaticMatchingProgressScopeIgnoresHeadOnlyTransportReplay(t *testing.T) {
	snapshot := clockolitime.TransportSnapshot{
		Repository: clockolitime.RepositoryScope{ID: 42, Branch: "clockoli/users/7", StorageLogin: "tester", HeadSHA: strings.Repeat("a", 40)},
	}
	before := automaticMatchingProgressScope(snapshot, attributionRunFlags{}, "codex", "model")
	snapshot.Repository.HeadSHA = strings.Repeat("b", 40)
	if !reflect.DeepEqual(before, automaticMatchingProgressScope(snapshot, attributionRunFlags{}, "codex", "model")) {
		t.Fatal("repository commit alone invalidated matching completion")
	}
	snapshot.Repository.StorageLogin = "other"
	if reflect.DeepEqual(before, automaticMatchingProgressScope(snapshot, attributionRunFlags{}, "codex", "model")) {
		t.Fatal("storage identity change retained old completion")
	}
}

func TestAutomaticSyncSelectsIndependentCompleteHarnesses(t *testing.T) {
	report := collectionReport{State: "partial", Harnesses: []collectionHarness{
		{Harness: "codex", State: "complete", Sources: 2},
		{Harness: "claude", State: "complete", Sources: 1},
		{Harness: "hermes", State: "partial", Sources: 1, ErrorCode: "io"},
		{Harness: "opencode", State: "unavailable"},
	}}
	selected, deferred, err := automaticSyncSelection(report)
	if err != nil || !selected["codex"] || !selected["claude"] || selected["hermes"] || selected["opencode"] || deferred != 1 {
		t.Fatalf("selection=%v deferred=%d err=%v", selected, deferred, err)
	}
	report.Harnesses[1].Missing = 1
	selected, deferred, err = automaticSyncSelection(report)
	if err != nil || !selected["claude"] || deferred != 2 {
		t.Fatalf("missing source selected: %v deferred=%d err=%v", selected, deferred, err)
	}
}

func TestAutomaticSyncCodexOnlyDefersOtherSources(t *testing.T) {
	report := collectionReport{State: "partial", Harnesses: []collectionHarness{
		{Harness: "codex", State: "complete", Sources: 2},
		{Harness: "claude", State: "partial", Sources: 1, Missing: 1, ErrorCode: "io"},
		{Harness: "hermes", State: "partial", Sources: 1, ErrorCode: "io"},
		{Harness: "opencode", State: "complete", Sources: 1},
	}}
	selected, deferred, err := automaticSyncSelectionForAgents(report, true)
	if err != nil || len(selected) != 1 || !selected["codex"] || deferred != 4 {
		t.Fatalf("codex-only selection=%v deferred=%d err=%v", selected, deferred, err)
	}
}

func TestAttributionSyncFirstRunRequiresConsentWithoutReadingHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "absent-claude"))
	t.Setenv("HERMES_HOME", filepath.Join(home, "absent-hermes"))
	t.Setenv("OPENCODE_HOME", filepath.Join(home, "absent-opencode"))
	var out, diag bytes.Buffer
	if code := Run([]string{"attribution", "sync"}, &out, &diag); code != 0 {
		t.Fatalf("first sync code=%d diag=%q", code, diag.String())
	}
	var report struct {
		State             string   `json:"state"`
		Histories         []string `json:"histories"`
		InferenceProvider string   `json:"inference_provider"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "consent_required" || report.InferenceProvider != "codex" || strings.Join(report.Histories, ",") != "codex,claude,hermes,opencode" {
		t.Fatalf("first sync report=%q err=%v", out.String(), err)
	}
	path, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("first sync wrote local attribution state before consent")
	}
}

func TestAttributionSyncHistoryOnlyConsentDoesNotAuthorizeInference(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	consentPath, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(consentPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "history-consent-v1.json"), []byte("{\"version\":1,\"history\":true}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	if code := Run([]string{"attribution", "sync"}, &out, &diag); code != 0 {
		t.Fatalf("code=%d diag=%q", code, diag.String())
	}
	var report attributionReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "consent_required" || report.InferenceProvider != "codex" {
		t.Fatalf("history-only consent unexpectedly authorized inference: report=%q err=%v", out.String(), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "activity.sqlite")); !os.IsNotExist(err) {
		t.Fatal("history-only consent initialized activity storage")
	}
	if _, err := os.Stat(filepath.Join(dir, "history-inference-consent-v2.json")); !os.IsNotExist(err) {
		t.Fatal("history-only consent silently granted inference")
	}
}

func TestAttributionUserCommandsAppearInHelp(t *testing.T) {
	var out, diag bytes.Buffer
	if code := Run([]string{"help", "diagnostics"}, &out, &diag); code != 0 {
		t.Fatalf("help code=%d diag=%q", code, diag.String())
	}
	for _, command := range []string{"clockoli attribution sync", "clockoli attribution preview", "clockoli attribution usage"} {
		if !strings.Contains(out.String(), command) {
			t.Fatalf("missing user command %q", command)
		}
	}
	if strings.Contains(out.String(), "attribution sync [--consent-history] [advanced overrides]") {
		t.Fatal("top-level help advertises unsupported sync overrides")
	}
	out.Reset()
	diag.Reset()
	if code := Run([]string{"attribution", "sync", "--help"}, &out, &diag); code != 0 || !strings.Contains(out.String(), "Codex, Claude Code, Hermes and OpenCode") || !strings.Contains(out.String(), "authenticated Codex CLI") {
		t.Fatalf("sync help omitted informed scope: code=%d out=%q diag=%q", code, out.String(), diag.String())
	}
}

func TestAttributionSyncRejectsSymlinkedClockoliAncestor(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "absent-claude"))
	t.Setenv("HERMES_HOME", filepath.Join(home, "absent-hermes"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(home, "absent-opencode"))
	path, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	clockoliDir := filepath.Dir(filepath.Dir(path))
	if err := os.MkdirAll(filepath.Dir(clockoliDir), 0700); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(home, "shared")
	if err := os.MkdirAll(filepath.Join(shared, "activity"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, clockoliDir); err != nil {
		t.Skip("symlink aliases are unavailable")
	}
	var out, diag bytes.Buffer
	if code := Run([]string{"attribution", "sync", "--consent-history"}, &out, &diag); code != 1 {
		t.Fatalf("unsafe ancestor accepted: code=%d out=%q", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(shared, "activity", "history-inference-consent-v2.json")); !os.IsNotExist(err) {
		t.Fatal("consent written through symlinked ancestor")
	}
}

func TestAttributionPreviewAndUsageNoArgumentDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	for _, command := range []string{"preview", "usage"} {
		var out, diag bytes.Buffer
		if code := Run([]string{"attribution", command}, &out, &diag); code != 0 {
			t.Fatalf("%s code=%d diag=%q", command, code, diag.String())
		}
		var report struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "uninitialized" {
			t.Fatalf("%s report=%q err=%v", command, out.String(), err)
		}
	}
}

func TestAttributionSyncConsentInitializesPrivateDefaultsAndReusesKeys(t *testing.T) {
	// No extension answers either request in this isolated profile. Use the
	// missing-bridge fixture deadline while still exercising both handshakes.
	previous := attributionBridgeWait
	attributionBridgeWait = 100 * time.Millisecond
	t.Cleanup(func() { attributionBridgeWait = previous })
	t.Setenv("CLOCKOLI_BRIDGE_DIR", "")
	if err := os.Unsetenv("CLOCKOLI_BRIDGE_DIR"); err != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "absent-claude"))
	t.Setenv("HERMES_HOME", filepath.Join(home, "absent-hermes"))
	t.Setenv("OPENCODE_HOME", filepath.Join(home, "absent-opencode"))
	consentPath, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(consentPath)
	var before []byte
	for pass := 0; pass < 2; pass++ {
		args := []string{"attribution", "sync"}
		if pass == 0 {
			args = append(args, "--consent-history")
		}
		var out, diag bytes.Buffer
		if code := Run(args, &out, &diag); code != 1 {
			t.Fatalf("pass %d: code=%d diag=%q report=%q", pass, code, diag.String(), out.String())
		}
		var report struct {
			State             string   `json:"state"`
			Reason            string   `json:"reason"`
			Histories         []string `json:"histories"`
			InferenceProvider string   `json:"inference_provider"`
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "partial" || report.Reason != "time_snapshot_unavailable" || report.InferenceProvider != "codex" || strings.Join(report.Histories, ",") != "codex,claude,hermes,opencode" {
			t.Fatalf("pass %d: report=%q err=%v", pass, out.String(), err)
		}
		base, err := os.UserConfigDir()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(filepath.Join(base, "clockoli", "bridge", "request.json")); err != nil {
			t.Fatalf("pass %d: missing private bridge request: %v", pass, err)
		}
		for _, name := range []string{"history-inference-consent-v2.json", "identity.key", "alias.key", "activity.sqlite"} {
			info, err := os.Lstat(filepath.Join(root, name))
			if err != nil || !info.Mode().IsRegular() || privatefs.Perm(filepath.Join(root, name), info) != 0600 {
				t.Fatalf("pass %d: private %s unavailable", pass, name)
			}
		}
		info, err := os.Lstat(filepath.Join(root, "cache"))
		if err != nil || !info.IsDir() || privatefs.Perm(filepath.Join(root, "cache"), info) != 0700 {
			t.Fatalf("pass %d: private cache unavailable", pass)
		}
		key, err := os.ReadFile(filepath.Join(root, "alias.key"))
		if err != nil || len(key) != 32 {
			t.Fatalf("pass %d: alias key unavailable", pass)
		}
		if pass == 0 {
			before = key
			consent, err := os.ReadFile(consentPath)
			if err != nil || string(consent) != "{\"version\":2,\"histories\":[\"codex\",\"claude\",\"hermes\",\"opencode\"],\"inference_provider\":\"codex\"}\n" {
				t.Fatal("one-time consent omitted the selected histories or inference provider")
			}
		} else if !bytes.Equal(before, key) {
			t.Fatal("alias key changed across sync")
		}
	}
}
