package clockoli

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestAutomaticSourceMapOpenCodeLegacyMixedAndMissingTextFailClosed(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "absent-claude"))
	t.Setenv("OPENCODE_DATA_DIR", root)
	db, err := sql.Open("sqlite", filepath.Join(root, "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE session(id TEXT);CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT);CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);`,
		`INSERT INTO session VALUES('ses_synthetic');INSERT INTO message VALUES('msg_synthetic','ses_synthetic',1796100000000,'{"role":"user"}');INSERT INTO part VALUES('p','msg_synthetic','ses_synthetic','{"type":"text","text":"Fix synthetic issue"}',1796100000000);`,
	} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := automaticAttributionSourceMap(context.Background(), "")
	if err != nil || len(got) != 1 {
		t.Fatalf("SQLite map=%+v err=%v", got, err)
	}
	for _, entry := range got {
		if entry.Agent != "opencode" || entry.NativeSessionID != "ses_synthetic" {
			t.Fatalf("wrong native map: %+v", entry)
		}
	}
	if _, err = db.Exec(`DELETE FROM part`); err != nil {
		t.Fatal(err)
	}
	if got, err = automaticAttributionSourceMap(context.Background(), ""); err == nil || got != nil {
		t.Fatal("missing user text accepted")
	}
	if _, err = db.Exec(`INSERT INTO part VALUES('p','msg_synthetic','ses_synthetic','{"type":"text","text":"Fix synthetic issue"}',1796100000000)`); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(root, "storage", "session")
	if err = os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(legacy, "ses_legacy.json"), []byte(`{"id":"ses_legacy"}`), 0600); err != nil {
		t.Fatal(err)
	}
	legacyMessages := filepath.Join(root, "storage", "message", "ses_legacy")
	if err = os.MkdirAll(legacyMessages, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(legacyMessages, "msg_legacy.json"), []byte(`{"id":"msg_legacy","sessionID":"ses_legacy","role":"user","time":{"created":1796100000000}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err = automaticAttributionSourceMap(context.Background(), ""); err == nil || got != nil {
		t.Fatal("mixed JSON and SQLite accepted")
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(root, "opencode.db")); err != nil {
		t.Fatal(err)
	}
	if got, err = automaticAttributionSourceMap(context.Background(), ""); err == nil || got != nil {
		t.Fatal("legacy-only JSON accepted")
	}
}
