package clockoli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAutomaticWindowedCollectUsesLiveHermesWithoutSeal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HERMES_HOME", filepath.Join(home, "hermes"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "no-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "no-claude"))
	t.Setenv("OPENCODE_HOME", filepath.Join(home, "no-opencode"))
	db, path := syntheticLiveHermes(t, filepath.Join(home, "hermes"), ".")
	defer db.Close()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := db.Exec(`UPDATE sessions SET started_at=? WHERE id='synthetic'`, now.Add(-24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE messages SET timestamp=? WHERE id=1`, now.Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	code := runPersistentCollect([]string{"collect", "--db", filepath.Join(root, "activity.sqlite"), "--harness", "hermes", "--activity-start-utc", now.Add(-7 * 24 * time.Hour).Format(time.RFC3339), "--activity-end-utc", now.Add(time.Hour).Format(time.RFC3339)}, &out, &diag)
	var report collectionReport
	if code != 0 || json.Unmarshal(out.Bytes(), &report) != nil || len(report.Harnesses) != 1 || report.Harnesses[0].Sources != 1 || report.Harnesses[0].State != "complete" && report.Harnesses[0].State != "partial" || report.Harnesses[0].State == "complete" && report.Harnesses[0].Observations == 0 || report.Harnesses[0].State == "partial" && report.Harnesses[0].Observations != 0 {
		t.Fatalf("windowed collector must either publish verified rows or defer: code=%d state=%q diagnostics=%q", code, report.State, diag.String())
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatal("read-only collection changed live WAL")
	}
	entries, err := filepath.Glob(filepath.Join(root, "hermes-*.sqlite"))
	if err != nil || len(entries) != 0 {
		t.Fatal("windowed collection copied the Hermes database")
	}
}
