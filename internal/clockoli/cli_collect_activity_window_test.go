package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"

	_ "modernc.org/sqlite"
)

func TestNormalCollectBoundsNativeActivityAndKeepsLaterChanges(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("WAKATIME_HOME", filepath.Join(root, "wakatime"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "opencode"))
	start := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	end := start.Add(15 * 24 * time.Hour)
	old := start.Add(-time.Hour)
	recent := start.Add(time.Hour)
	codex := filepath.Join(root, "codex", "sessions", "2026", "12", "11", "synthetic.jsonl")
	claude := filepath.Join(root, "claude", "projects", "synthetic", "synthetic.jsonl")
	for _, path := range []string{codex, claude} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	codexLine := func(at time.Time, turn string) string {
		return `{"timestamp":"` + at.Format(time.RFC3339) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"` + turn + `"}}` + "\n"
	}
	claudeLine := func(at time.Time, id string) string {
		return `{"type":"user","sessionId":"synthetic","uuid":"` + id + `","timestamp":"` + at.Format(time.RFC3339) + `","message":{"role":"user","content":"synthetic"}}` + "\n"
	}
	if err := os.WriteFile(codex, []byte(codexLine(old, "old")+codexLine(recent, "recent")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claude, []byte(claudeLine(old, "old")+claudeLine(recent, "recent")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "opencode"), 0700); err != nil {
		t.Fatal(err)
	}
	native, err := sql.Open("sqlite", filepath.Join(root, "opencode", "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	if _, err = native.Exec(`CREATE TABLE session(id TEXT,directory TEXT); CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT); INSERT INTO session VALUES('synthetic','/synthetic');`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id             string
		seq, timestamp int64
	}{{"old", 1, old.UnixMilli()}, {"recent", 2, recent.UnixMilli()}} {
		if _, err = native.Exec(`INSERT INTO session_message VALUES(?,'synthetic','user',?,?,'{"role":"user"}')`, row.id, row.seq, row.timestamp); err != nil {
			t.Fatal(err)
		}
	}
	db := filepath.Join(root, "private", "activity.sqlite")
	run := func(harness string) collectionReport {
		t.Helper()
		var out, diag bytes.Buffer
		args := []string{"collect", "--db", db, "--harness", harness, "--activity-start-utc", start.Format(time.RFC3339Nano), "--activity-end-utc", end.Format(time.RFC3339Nano)}
		if code := runPersistentCollect(args, &out, &diag); code != 0 {
			t.Fatalf("%s code %d: %s", harness, code, diag.String())
		}
		var report collectionReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if len(report.Harnesses) != 1 {
			t.Fatalf("%s: %+v", harness, report)
		}
		if bytes.Contains(out.Bytes(), []byte(root)) || bytes.Contains(diag.Bytes(), []byte(root)) {
			t.Fatal("private path leaked")
		}
		return report
	}
	for _, harness := range []string{"codex", "claude", "opencode"} {
		got := run(harness)
		if got.State != "complete" || got.Summary == nil || got.Harnesses[0].Observations != 1 {
			t.Fatalf("%s initial window: %+v", harness, got)
		}
	}
	store, err := activitystore.OpenExisting(context.Background(), activitystore.Options{DBPath: db, ConfigDir: filepath.Dir(db)})
	if err != nil {
		t.Fatal(err)
	}
	sources, err := ai.LocalOpenCodeSQLiteSources(context.Background())
	if err != nil || len(sources) != 1 {
		t.Fatalf("OpenCode source inventory: count=%d err=%v", len(sources), err)
	}
	source := sources[0]
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		t.Fatal(err)
	}
	cursor, ok, err := store.Cursor(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("OpenCode cursor: %v", err)
	}
	read, err := ai.ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	window, e := ai.ReadLocalOpenCodeWindow(context.Background(), source, start, end, false, nil)
	if e != nil {
		t.Fatal(e)
	}
	selected, err := activitycollect.OpenCodeWindowFingerprint(store, id, window.Read.Records)
	if err != nil || selected != cursor.Fingerprint {
		t.Fatal("windowed OpenCode fingerprint did not match native filtered metadata")
	}
	full, err := activitycollect.OpenCodeMetadataFingerprint(store, id, read.Records)
	if err != nil || full == cursor.Fingerprint {
		t.Fatal("full-history fingerprint unexpectedly matched windowed cursor")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codex, []byte(codexLine(old, "old")+codexLine(recent, "recent")+codexLine(start.Add(9*24*time.Hour), "later")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claude, []byte(claudeLine(old, "old")+claudeLine(recent, "recent")+claudeLine(start.Add(9*24*time.Hour), "later")), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := native.Exec(`UPDATE session_message SET time_created=? WHERE id='recent'; INSERT INTO session_message VALUES('later','synthetic','user',3,?, '{"role":"user"}')`, start.Add(8*24*time.Hour).UnixMilli(), start.Add(9*24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for i, harness := range []string{"codex", "claude"} {
		got := run(harness)
		if got.State != "complete" || got.Summary == nil || got.Summary.Observations != int64(4+i) {
			t.Fatalf("%s catch-up and change: %+v summary=%+v", harness, got, got.Summary)
		}
	}
	got := run("opencode")
	if got.State != "complete" || got.Harnesses[0].State != "complete" || got.Summary == nil || got.Summary.Observations != 6 {
		t.Fatalf("OpenCode changed window must reconcile eligible evidence: %+v summary=%+v", got, got.Summary)
	}
}

func TestCollectionActivityReportsActualSourcesAndVerifiedBytes(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	project := filepath.Join(root, "claude", "projects", "fixture")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"source-a", "source-b"} {
		line := `{"type":"user","sessionId":"` + id + `","uuid":"` + id +
			`","timestamp":"2026-12-03T13:00:00Z","message":{"role":"user","content":"fixture"}}` + "\n"
		if err := os.WriteFile(filepath.Join(project, id+".jsonl"), []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var snapshots []collectionActivity
	var out, diag bytes.Buffer
	db := filepath.Join(root, "private", "activity.sqlite")
	args := []string{"collect", "--db", db, "--harness", "claude"}
	if code := collectPass(args, &out, &diag, nil, func(snapshot collectionActivity) {
		snapshots = append(snapshots, snapshot)
	}); code != 0 {
		t.Fatalf("collect code %d: %s", code, diag.String())
	}
	if len(snapshots) != 2 || snapshots[0] != (collectionActivity{Harness: "claude", Total: 2}) {
		t.Fatalf("unexpected initial source progress: %+v", snapshots)
	}
	second := snapshots[1]
	if second.Harness != "claude" || second.Index != 1 || second.Total != 2 || second.CheckedBytes <= 0 {
		t.Fatalf("expected measured progress after first source: %+v", second)
	}
}
