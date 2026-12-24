package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"github.com/Clockoli/cli/internal/testfs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	_ "modernc.org/sqlite"
)

func TestHermesCollectUnavailableWithoutInstalledHistory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("HERMES_HOME", filepath.Join(root, "absent-hermes"))
	db := filepath.Join(root, "absent-storage", "activity.sqlite")
	var out, errOut bytes.Buffer
	if code := Run([]string{"collect", "--harness", "hermes", "--db", db}, &out, &errOut); code != 0 {
		t.Fatalf("unavailable harness returned %d", code)
	}
	var report collectionReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "unavailable" || len(report.Harnesses) != 1 || report.Harnesses[0].State != "unavailable" || report.Harnesses[0].ErrorCode != "" || report.Summary != nil {
		t.Fatal("absent Hermes installation was treated as a failure")
	}
	if _, err := os.Stat(filepath.Dir(db)); !os.IsNotExist(err) {
		t.Fatal("unavailable collection initialized local storage")
	}
	if strings.Contains(out.String()+errOut.String(), root) {
		t.Fatal("unavailable report exposed a private path")
	}
}

func TestOpenCodeCollectUnavailableWithoutInstalledHistory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent"))
	db := filepath.Join(root, "not-created", "activity.sqlite")
	var out, errOut bytes.Buffer
	if code := Run([]string{"collect", "--harness", "opencode", "--db", db}, &out, &errOut); code != 0 {
		t.Fatalf("uninstalled: %d %s", code, errOut.String())
	}
	var report collectionReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "unavailable" || len(report.Harnesses) != 1 || report.Harnesses[0].State != "unavailable" || report.Harnesses[0].ErrorCode != "" || report.Summary != nil {
		t.Fatalf("absence was reported as failure: %+v %v", report, err)
	}
	if _, err := os.Stat(filepath.Dir(db)); !os.IsNotExist(err) {
		t.Fatal("created activity storage without history")
	}
	if strings.Contains(out.String()+errOut.String(), root) {
		t.Fatal("private path leaked")
	}
}

func TestOpenCodeCollectCLIReconcilesWALFailureMissingAndReappearance(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	sourceDir := filepath.Join(root, "sources")
	t.Setenv("OPENCODE_DATA_DIR", sourceDir)
	if err := os.Mkdir(sourceDir, 0700); err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(sourceDir, "opencode.db")
	native, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = native.Close() })
	initialSchema := `CREATE TABLE session(id TEXT,directory TEXT); CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT); INSERT INTO session VALUES('private-session','/private/project');`
	firstRow := `INSERT INTO session_message VALUES('private-message','private-session','assistant',1,1795600000001,'{"role":"assistant","tokens":{"input":4,"output":2}}');`
	secondRow := `INSERT INTO session_message VALUES('private-second','private-session','user',2,1795600000002,'{"role":"user"}');`
	if _, err := native.Exec(`PRAGMA journal_mode=WAL;` + initialSchema + firstRow); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private")
	db := filepath.Join(private, "activity.sqlite")
	run := func() collectionReport {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := Run([]string{"collect", "--harness", "opencode", "--db", db}, &out, &errOut); code != 0 {
			t.Fatalf("collect: %d %s", code, errOut.String())
		}
		for _, secret := range []string{root, "private-session", "private-message", "/private/project", `tokens`} {
			if strings.Contains(out.String()+errOut.String(), secret) {
				t.Fatal("source path, native identity, or content leaked")
			}
		}
		var report collectionReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Harnesses) != 1 {
			t.Fatalf("invalid collection report: %v", err)
		}
		return report
	}
	first := run()
	if first.State != "complete" || first.Summary == nil || first.Summary.Observations != 1 || first.Summary.UsageEvents != 1 || first.Harnesses[0].Observations != 1 || first.Harnesses[0].UsageEvents != 1 {
		t.Fatalf("initial: %+v", first)
	}
	if again := run(); again.State != "complete" || again.Harnesses[0].Observations != 0 || again.Summary.Observations != 1 {
		t.Fatalf("same file: %+v", again)
	}
	if _, err := native.Exec(secondRow); err != nil {
		t.Fatal(err)
	}
	if late := run(); late.State != "complete" || late.Summary.Observations != 2 || late.Summary.UsageEvents != 1 {
		t.Fatalf("WAL append: %+v", late)
	}
	if _, err := native.Exec(`DROP TABLE session_message`); err != nil {
		t.Fatal(err)
	}
	if failed := run(); failed.State != "partial" || failed.Harnesses[0].State != "partial" || failed.Summary.Observations != 2 || !failed.Summary.Partial || failed.Summary.Outcomes[0].Status != "partial" || failed.Harnesses[0].Missing != 0 {
		t.Fatalf("malformed SQLite destroyed history: %+v", failed)
	}
	if _, err := native.Exec(`CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT);` + firstRow + secondRow); err != nil {
		t.Fatal(err)
	}
	if recovered := run(); recovered.State != "complete" || recovered.Summary.Observations != 2 {
		t.Fatalf("recovery: %+v", recovered)
	}
	if err := native.Close(); err != nil {
		t.Fatal(err)
	}
	// A root that becomes a non-directory is a failure, not empty discovery.
	moved := filepath.Join(root, "sources-hidden")
	if err := os.Rename(sourceDir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sourceDir, []byte("private content"), 0600); err != nil {
		t.Fatal(err)
	}
	if failed := run(); failed.State != "partial" || failed.Harnesses[0].ErrorCode != "discovery" || failed.Harnesses[0].Missing != 0 || failed.Summary.Outcomes[0].Status != "complete" {
		t.Fatalf("failed discovery marked missing: %+v", failed)
	}
	if err := os.Remove(sourceDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, sourceDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sourcePath); err != nil {
		t.Fatal(err)
	}
	if missing := run(); missing.State != "unavailable" || missing.Harnesses[0].Missing != 1 || missing.Summary.Observations != 2 || !missing.Summary.Partial || missing.Summary.Outcomes[0].Status != "missing" {
		t.Fatalf("empty discovery: %+v", missing)
	}
	if again := run(); again.Harnesses[0].Missing != 0 || again.Summary.Observations != 2 {
		t.Fatalf("repeated empty discovery: %+v", again)
	}
	native, err = sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := native.Exec(initialSchema + firstRow + secondRow); err != nil {
		t.Fatal(err)
	}
	if returned := run(); returned.State != "complete" || returned.Summary.Observations != 2 || returned.Harnesses[0].Missing != 0 || !returned.Summary.Complete {
		t.Fatalf("reappearance: %+v", returned)
	}
	if reopened := run(); reopened.State != "complete" || reopened.Summary.Observations != 2 || reopened.Harnesses[0].Observations != 0 {
		t.Fatalf("reopened storage: %+v", reopened)
	}
}

func TestCollectCustomDBRejectsSharedParentWithoutChmod(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	path := filepath.Join(root, "codex", "sessions", "2026", "11", "27", "synthetic.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"timestamp":"2026-11-27T00:00:00Z","type":"event_msg","payload":{"type":"task_started","turn_id":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "shared")
	if err := os.Mkdir(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := testfs.Chmod(parent, 0755); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(parent, "activity.sqlite")
	var out, errOut bytes.Buffer
	if code := Run([]string{"collect", "--harness", "codex", "--db", db}, &out, &errOut); code != 1 {
		t.Fatalf("unsafe custom database directory accepted: exit=%d", code)
	}
	info, err := os.Stat(parent)
	if err != nil || !os.SameFile(before, info) || info.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("changed caller-owned directory permissions: %v", err)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("created database in rejected directory")
	}
	if strings.Contains(errOut.String(), db) || strings.Contains(errOut.String(), path) {
		t.Fatal("reported private path")
	}
}

func TestCollectLargeResetStagesAcrossCLIReopen(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("WAKATIME_HOME", filepath.Join(root, "wakatime"))
	home := filepath.Join(root, ".codex")
	t.Setenv("CODEX_HOME", home)
	path := filepath.Join(home, "sessions", "2026", "11", "27", "synthetic.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	old := `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"old"}}` + "\n"
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private")
	db := filepath.Join(private, "activity.sqlite")
	run := func() collectionReport {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := Run([]string{"collect", "--harness", "codex", "--db", db}, &out, &errOut); code != 0 {
			t.Fatalf("collect code %d: %s", code, errOut.String())
		}
		var report collectionReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), root) || strings.Contains(out.String(), "old") || strings.Contains(errOut.String(), root) {
			t.Fatal("private data in report")
		}
		return report
	}
	if report := run(); report.State != "complete" || report.Summary.Observations != 1 {
		t.Fatalf("initial %+v", report)
	}
	line := `{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"task_started","turn_id":"new"}}` + "\n"
	if err := os.WriteFile(path, []byte(strings.Repeat(line, 10001)), 0600); err != nil {
		t.Fatal(err)
	}
	first := run()
	if first.State != "partial" || first.Harnesses[0].ErrorCode != "budget" || first.Harnesses[0].Observations != 0 || first.Summary.Observations != 1 || first.Summary.Complete || !first.Summary.Partial {
		t.Fatalf("stage privacy/counts %+v", first)
	}
	// A discovery error must not treat an absent source list as exhaustive.
	store, err := activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: private, DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.SourceID("codex", "jsonl", canonical)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.Stage(context.Background(), id); err != nil || !ok {
		t.Fatalf("replacement was not staged before discovery error: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	brokenDiscovery := filepath.Join(home, "archived_sessions")
	if err := os.WriteFile(brokenDiscovery, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	failed := run()
	if failed.State != "partial" || failed.Harnesses[0].ErrorCode != "discovery" || failed.Harnesses[0].Missing != 0 {
		t.Fatalf("failed discovery: %+v", failed)
	}
	store, err = activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: private, DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.Stage(context.Background(), id); err != nil || !ok {
		t.Fatalf("failed discovery discarded stage: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(brokenDiscovery); err != nil {
		t.Fatal(err)
	}
	second := run()
	if second.State != "complete" || second.Harnesses[0].Observations != 10001 || second.Summary.Observations != 10001 || second.Summary.Turns != 1 || !second.Summary.Complete {
		t.Fatalf("promotion %+v", second)
	}
	third := run()
	if third.State != "complete" || third.Summary.Observations != 10001 || third.Harnesses[0].Observations != 0 {
		t.Fatalf("idempotence %+v", third)
	}
}

func TestCollectSelectedHarnessStateDoesNotInheritUnrelatedPartialSummary(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("WAKATIME_HOME", filepath.Join(root, "wakatime"))
	t.Setenv("CODEX_HOME", filepath.Join(root, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, ".claude"))
	path := filepath.Join(root, ".codex", "sessions", "2026", "11", "27", "synthetic.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private")
	db := filepath.Join(private, "activity.sqlite")
	store, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: private, DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	id := store.ScopedID("source", "unrelated-claude")
	if err := store.Apply(context.Background(), activitystore.Batch{
		Source:  activitystore.Source{ID: id, Harness: "claude", Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Fingerprint: store.ScopedID("fingerprint", "synthetic"), Status: "partial"}},
		Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "parse"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Run([]string{"collect", "--harness", "codex", "--db", db}, &out, &errOut); code != 0 {
		t.Fatalf("collect returned %d: %s", code, errOut.String())
	}
	var report collectionReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "complete" || len(report.Harnesses) != 1 || report.Harnesses[0].State != "complete" || report.Summary == nil || !report.Summary.Partial {
		t.Fatalf("selected state vs global summary: %+v %v", report, err)
	}
}

func TestCollectCodexPersistsAcrossRunsWithoutDuplicateOrLostLateTurn(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("WAKATIME_HOME", filepath.Join(root, "wakatime"))
	codexHome := filepath.Join(root, ".codex")
	t.Setenv("CODEX_HOME", codexHome)
	path := filepath.Join(codexHome, "sessions", "2026", "11", "27", "synthetic.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	start := `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"synthetic-session"}}` + "\n" +
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"synthetic-turn"}}` + "\n"
	if err := os.WriteFile(path, []byte(start), 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private")
	dbPath := filepath.Join(private, "activity.sqlite")
	collect := func(wantEvents int64) {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := Run([]string{"collect", "--harness", "codex", "--db", dbPath}, &out, &errOut); code != 0 {
			t.Fatalf("collect returned %d: %s", code, errOut.String())
		}
		var report struct {
			State   string                `json:"state"`
			Summary activitystore.Summary `json:"summary"`
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "complete" || report.Summary.Observations != wantEvents || report.Summary.Turns != 1 || !report.Summary.Complete {
			t.Fatalf("inaccurate persisted activity: %+v, %v", report, err)
		}
		if strings.Contains(out.String(), root) || strings.Contains(out.String(), "synthetic-session") || strings.Contains(out.String(), "synthetic-turn") || strings.Contains(errOut.String(), root) {
			t.Fatal("collect exposed local metadata")
		}
	}
	collect(1)
	collect(1)
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString(`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"task_complete","turn_id":"synthetic-turn"}}` + "\n")
	if closeErr := fh.Close(); err != nil || closeErr != nil {
		t.Fatal("append failed")
	}
	collect(2)
	brokenDiscovery := filepath.Join(codexHome, "archived_sessions")
	if err := os.WriteFile(brokenDiscovery, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	var discoveryOut, discoveryErr bytes.Buffer
	if code := Run([]string{"collect", "--harness", "codex", "--db", dbPath}, &discoveryOut, &discoveryErr); code != 0 {
		t.Fatalf("failed-discovery collect returned %d: %s", code, discoveryErr.String())
	}
	var discovery struct {
		State   string                `json:"state"`
		Summary activitystore.Summary `json:"summary"`
	}
	if err := json.Unmarshal(discoveryOut.Bytes(), &discovery); err != nil || discovery.State != "partial" || !discovery.Summary.Complete || len(discovery.Summary.Outcomes) != 1 || discovery.Summary.Outcomes[0].Status != "complete" {
		t.Fatalf("failed discovery incorrectly marked a stored source missing: %+v, %v", discovery, err)
	}
	if err := os.Remove(brokenDiscovery); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	var missingOut, missingErr bytes.Buffer
	if code := Run([]string{"collect", "--harness", "codex", "--db", dbPath}, &missingOut, &missingErr); code != 0 {
		t.Fatalf("missing-source collect returned %d: %s", code, missingErr.String())
	}
	var missing struct {
		State     string                `json:"state"`
		Summary   activitystore.Summary `json:"summary"`
		Harnesses []collectionHarness   `json:"harnesses"`
	}
	if err := json.Unmarshal(missingOut.Bytes(), &missing); err != nil || missing.State != "unavailable" || !missing.Summary.Partial || missing.Summary.Observations != 2 || len(missing.Summary.Outcomes) != 1 || missing.Summary.Outcomes[0].Status != "missing" {
		t.Fatalf("vanished source was not marked missing without deleting history: %+v, %v", missing, err)
	}
	if err := os.WriteFile(path, []byte(start+`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"task_complete","turn_id":"synthetic-turn"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	collect(2)
}
