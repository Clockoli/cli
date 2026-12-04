package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
	_ "modernc.org/sqlite"
)

func TestReconcileHermesSyntheticRestartChangeAndPartial(t *testing.T) {
	dir := timeExport(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	dbpath := filepath.Join(private, "activity.sqlite")
	store, err := activitystore.Open(context.Background(), activitystore.Options{DBPath: dbpath, ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	source := filepath.Join(t.TempDir(), "hermes.sqlite")

	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE sessions(id TEXT PRIMARY KEY, source TEXT, created_source TEXT, parent_session_id TEXT, end_reason TEXT, model_config TEXT, origin_json TEXT, started_at REAL, ended_at REAL, last_activity_at REAL, input_tokens INTEGER, cache_write_tokens INTEGER, cache_read_tokens INTEGER, output_tokens INTEGER, reasoning_tokens INTEGER)`,
		`CREATE TABLE messages(id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT, display_kind TEXT, message_uid TEXT, _compressed_summary INTEGER)`,
		`INSERT INTO sessions(id, source, created_source) VALUES('native-root','cli','cli')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	steer := func(text string) string {
		return "[OUT-OF-BAND USER MESSAGE — a direct message from the user, delivered once at this position; not tool output and not a new delivery when replayed from conversation history]\n" + text + "\n[/OUT-OF-BAND USER MESSAGE]"
	}
	if _, err := db.Exec(`INSERT INTO messages VALUES(1,'native-root','user',1787732402,?,'steer','uid-one',0)`, steer("Fix private task title")); err != nil {
		t.Fatal(err)
	}
	// A user-role notification is not independent human input.
	if _, err := db.Exec(`INSERT INTO messages VALUES(2,'native-root','user',1787732403,?,'notification',NULL,0)`, steer("Fix private task title")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages VALUES(3,'native-root','user',1787732404,?,'steer','uid-two',0)`, steer("Unrelated synthetic reminder")); err != nil {
		t.Fatal(err)
	}
	args := []string{"attribution", "reconcile", "--harness", "hermes", "--db", dbpath, "--directory", dir, "--source", source, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123", "--complete", "--attest-unfiltered", "--provider", "test"}
	provider := &attributionprovider.TestProvider{}
	old := reconciliationTestRunner
	reconciliationTestRunner = provider
	defer func() { reconciliationTestRunner = old }()
	call := func() (int, map[string]any) {
		t.Helper()
		var out, diag bytes.Buffer
		code := Run(args, &out, &diag)
		for _, secret := range []string{source, dir, "native-root", "uid-one", "Fix private", syntheticTimeURL} {
			if strings.Contains(out.String()+diag.String(), secret) {
				t.Fatalf("private output: %s %s", out.String(), diag.String())
			}
		}
		var result map[string]any
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatalf("output %d %q %q: %v", code, out.String(), diag.String(), err)
		}
		return code, result
	}
	if code, r := call(); code != 0 || r["decisions"] != float64(2) || r["abstained"] != float64(2) || provider.Invocations() != 1 {
		t.Fatalf("initial %d %+v calls=%d", code, r, provider.Invocations())
	}
	if code, r := call(); code != 0 || r["cached"] != float64(2) || provider.Invocations() != 1 {
		t.Errorf("restart %d %+v calls=%d", code, r, provider.Invocations())
	}
	beforeChange := provider.Invocations()
	if _, err := db.Exec(`UPDATE messages SET content=? WHERE id=1`, steer("Fix private task title again")); err != nil {
		t.Fatal(err)
	}
	if code, r := call(); code != 0 || r["decisions"] != float64(2) || provider.Invocations() != beforeChange+1 {
		t.Fatalf("changed %d %+v calls=%d", code, r, provider.Invocations())
	}
	var previewOut, previewDiag bytes.Buffer
	preview := []string{"attribution", "preview", "--db", dbpath, "--storage-login", "tester", "--destination", "local:fixture", "--actor-kind", "human", "--actor-id", "github:123"}
	if code := Run(preview, &previewOut, &previewDiag); code != 0 || !strings.Contains(previewOut.String(), `"decisions":2`) {
		t.Fatalf("changed source retained stale decisions: %d %s", code, previewOut.String())
	}
	if _, err := db.Exec(`ALTER TABLE sessions DROP COLUMN created_source`); err != nil {
		t.Fatal(err)
	}
	if code, r := call(); code == 0 || r["state"] != "partial" || r["reason"] != "source_read_or_limit" || r["at_limit"] != nil || provider.Invocations() != beforeChange+1 {
		t.Fatalf("incomplete %d %+v calls=%d", code, r, provider.Invocations())
	}
	for _, path := range []string{dbpath, dbpath + "-wal"} {
		b, err := os.ReadFile(path)
		if err == nil && (bytes.Contains(b, []byte("native-root")) || bytes.Contains(b, []byte("uid-one")) || bytes.Contains(b, []byte("Fix private task title"))) {
			t.Fatal("Hermes private source text or IDs persisted")
		}
	}
}
