package clockoli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestCollectAllReconcilesEmptyHarnessAlongsidePresentSource(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "absent-claude"))
	hermesHome := filepath.Join(root, "hermes")
	t.Setenv("HERMES_HOME", hermesHome)
	hermesCLISource(t, hermesHome, ".")
	codex := filepath.Join(root, "codex")
	t.Setenv("CODEX_HOME", codex)
	codexFile := filepath.Join(codex, "sessions", "2026", "11", "27", "synthetic.jsonl")
	if err := os.MkdirAll(filepath.Dir(codexFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexFile, []byte(`{"timestamp":"2026-11-27T00:00:00Z","type":"event_msg","payload":{"type":"task_started","turn_id":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	openCodeDir := filepath.Join(root, "opencode")
	t.Setenv("OPENCODE_DATA_DIR", openCodeDir)
	if err := os.Mkdir(openCodeDir, 0700); err != nil {
		t.Fatal(err)
	}
	openCodeFile := filepath.Join(openCodeDir, "opencode.db")
	native, err := sql.Open("sqlite", openCodeFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := native.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE session(id TEXT,directory TEXT); CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT); INSERT INTO session VALUES('private-session','/private/project'); INSERT INTO session_message VALUES('private-message','private-session','assistant',1,1795600000001,'{"role":"assistant","tokens":{"input":4}}');`); err != nil {
		_ = native.Close()
		t.Fatal(err)
	}
	private := filepath.Join(root, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	activityDB := filepath.Join(private, "activity.sqlite")
	run := func() collectionReport {
		t.Helper()
		var output, errors bytes.Buffer
		if code := Run([]string{"collect", "--harness", "all", "--db", activityDB}, &output, &errors); code != 0 {
			t.Fatalf("collect all exit %d", code)
		}
		var report collectionReport
		if err := json.Unmarshal(output.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	first := run()
	if first.Summary == nil || first.Summary.Observations != 3 || !first.Summary.Complete {
		t.Fatalf("initial mixed sources: %+v", first)
	}
	if err := native.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(openCodeFile); err != nil {
		t.Fatal(err)
	}
	missing := run()
	if missing.Summary == nil || missing.Summary.Observations != 3 || !missing.Summary.Partial || missing.Summary.Complete {
		t.Fatalf("missing OpenCode source was lost or treated complete: %+v", missing)
	}
	for _, harness := range missing.Harnesses {
		if harness.Harness == "opencode" {
			if harness.Missing != 1 || harness.State != "unavailable" {
				t.Fatalf("mixed-source missing reconciliation: %+v", harness)
			}
			return
		}
	}
	t.Fatal("OpenCode harness missing from collection report")
}
