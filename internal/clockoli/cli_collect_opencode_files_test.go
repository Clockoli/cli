package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	_ "modernc.org/sqlite"
)

func TestOpenCodeLegacyFilesAlongsideSQLite(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	data := filepath.Join(root, "opencode")
	t.Setenv("OPENCODE_DATA_DIR", data)
	session := filepath.Join(data, "storage", "session", "project")
	messages := filepath.Join(data, "storage", "message", "ses_fixture")
	for _, dir := range []string{data, session, messages} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(session, "ses_fixture.json"), []byte(`{"id":"ses_fixture"}`), 0600); err != nil {
		t.Fatal(err)
	}
	message := filepath.Join(messages, "msg_fixture.json")
	put := func(body string) {
		t.Helper()
		if err := os.WriteFile(message, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(`{"id":"msg_fixture","sessionID":"ses_fixture","role":"assistant","time":{"created":1795600000000},"tokens":{"input":4,"output":2},"parts":[{"text":"private-secret"}]}`)
	dbPath := filepath.Join(root, "private", "activity.db")
	legacyCursor := func() activitystore.CursorState {
		t.Helper()
		store, err := activitystore.OpenExisting(context.Background(), activitystore.Options{DBPath: dbPath, ConfigDir: filepath.Dir(dbPath)})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		canonical, err := filepath.EvalSymlinks(message)
		if err != nil {
			t.Fatal(err)
		}
		id, err := store.SourceID("opencode", "json", canonical)
		if err != nil {
			t.Fatal(err)
		}
		cursor, found, err := store.Cursor(context.Background(), id)
		if err != nil || !found {
			t.Fatalf("legacy source cursor missing: %v", err)
		}
		return cursor
	}
	run := func() collectionReport {
		t.Helper()
		var out, errs bytes.Buffer
		if code := Run([]string{"collect", "--harness", "opencode", "--db", dbPath}, &out, &errs); code != 0 {
			t.Fatalf("exit %d", code)
		}
		if bytes.Contains(append(out.Bytes(), errs.Bytes()...), []byte("private-secret")) || bytes.Contains(out.Bytes(), []byte(root)) {
			t.Fatal("private data disclosed")
		}
		var report collectionReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	first := run()
	if first.State != "complete" || first.Summary == nil || first.Summary.Observations != 1 || first.Summary.UsageEvents != 1 || first.Harnesses[0].Sources != 1 {
		t.Fatalf("legacy-only: %+v", first)
	}
	firstCursor := legacyCursor()
	again := run()
	if again.Harnesses[0].Observations != 0 || again.Summary.Observations != 1 {
		t.Fatalf("unchanged: %+v", again)
	}
	sqlitePath := filepath.Join(data, "opencode.db")
	native, err := sql.Open("sqlite", sqlitePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = native.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE session(id TEXT,directory TEXT); CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT); INSERT INTO session VALUES('ses_fixture','/private/project'); INSERT INTO session_message VALUES('msg_fixture','ses_fixture','assistant',1,1795600000000,'{"role":"assistant","tokens":{"input":7}}');`); err != nil {
		t.Fatal(err)
	}
	mixed := run()
	if mixed.State != "partial" || mixed.Harnesses[0].ErrorCode != "mixed_formats" || mixed.Harnesses[0].Sources != 2 || mixed.Summary.Observations != 1 || mixed.Summary.UsageEvents != 1 {
		t.Fatalf("overlapping formats must not duplicate native usage: state=%s error=%s sources=%d observations=%d usage=%d", mixed.State, mixed.Harnesses[0].ErrorCode, mixed.Harnesses[0].Sources, mixed.Summary.Observations, mixed.Summary.UsageEvents)
	}
	// A broken legacy discovery must not be interpreted as missing SQLite
	// or legacy files, even though the SQLite inventory succeeded.
	sessionRoot := filepath.Dir(session)
	hidden := sessionRoot + "-hidden"
	if err := os.Rename(sessionRoot, hidden); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionRoot, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if badDiscovery := run(); badDiscovery.State != "partial" || badDiscovery.Harnesses[0].ErrorCode != "discovery" || badDiscovery.Harnesses[0].Missing != 0 || badDiscovery.Summary.Observations != 1 {
		t.Fatalf("legacy discovery failure: %+v", badDiscovery)
	}
	if err := os.Remove(sessionRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(hidden, sessionRoot); err != nil {
		t.Fatal(err)
	}
	if err := native.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sqlitePath); err != nil {
		t.Fatal(err)
	}
	put(`{"id":"msg_fixture","sessionID":"ses_fixture","role":"assistant","time":{"created":1795600000000},"tokens":{"output":9}}`)
	changed := run()
	if changed.State != "complete" || changed.Summary.Observations != 1 || changed.Summary.UsageEvents != 1 || changed.Harnesses[0].Observations != 1 {
		t.Fatalf("replacement: %+v", changed)
	}
	changedCursor := legacyCursor()
	put(`{"id":"msg_fixture","sessionID":"ses_fixture","role":"tool","time":{"created":1795600000000}}`)
	failed := run()
	if failed.State != "partial" || failed.Summary.Observations != 1 || !failed.Summary.Partial || failed.Harnesses[0].Missing != 0 || legacyCursor().Generation != firstCursor.Generation+1 {
		t.Fatalf("invalid source: %+v", failed)
	}
	put(`{"id":"msg_fixture","sessionID":"ses_fixture","role":"assistant","time":{"created":1795600000000},"tokens":{"output":9}}`)
	if err := os.Remove(message); err != nil {
		t.Fatal(err)
	}
	missing := run()
	if missing.Harnesses[0].Missing != 1 || missing.Harnesses[0].Sources != 0 || missing.Summary.Observations != 1 || !missing.Summary.Partial {
		t.Fatalf("disappeared legacy source: %+v", missing)
	}
	// With no SQLite at all, legacy evidence must still be collected.
	put(`{"id":"msg_fixture","sessionID":"ses_fixture","role":"assistant","time":{"created":1795600000000},"tokens":{"output":9}}`)
	restored := run()
	if restored.Harnesses[0].Sources != 1 || restored.Harnesses[0].Missing != 0 || restored.Summary.Observations != 1 || restored.Summary.Partial || legacyCursor().Status != "complete" || legacyCursor().Generation != changedCursor.Generation+1 {
		t.Fatalf("legacy-only reappearance: %+v", restored)
	}
}
