package clockoli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func hermesCLIRun(t *testing.T, db string) collectionReport {
	t.Helper()
	var output, errors bytes.Buffer
	if code := Run([]string{"collect", "--harness", "hermes", "--db", db}, &output, &errors); code != 0 {
		t.Fatalf("Hermes collect exit %d", code)
	}
	if strings.Contains(output.String()+errors.String(), filepath.Dir(filepath.Dir(db))) || strings.Contains(output.String()+errors.String(), "native-private") || strings.Contains(output.String()+errors.String(), "PRIVATE CONTENT") {
		t.Fatal("private source material leaked in CLI output")
	}
	var report collectionReport
	if err := json.Unmarshal(output.Bytes(), &report); err != nil || len(report.Harnesses) != 1 || report.Harnesses[0].Harness != "hermes" {
		t.Fatal("invalid Hermes collection report")
	}
	return report
}

func hermesCLISource(t *testing.T, root, name string) (*sql.DB, string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.db")
	native, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = native.Close() })
	if _, err := native.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,timestamp REAL,message_uid TEXT,content TEXT); CREATE TABLE sessions(id TEXT PRIMARY KEY,started_at REAL,ended_at REAL,last_activity_at REAL,input_tokens INTEGER,cache_write_tokens INTEGER,cache_read_tokens INTEGER,output_tokens INTEGER,reasoning_tokens INTEGER); INSERT INTO sessions VALUES('native-private-session',NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL); INSERT INTO messages VALUES(1,'native-private-session','assistant',1795626000,'native-private-uid','PRIVATE CONTENT')`); err != nil {
		t.Fatal(err)
	}
	return native, path
}

func hermesCLIStore(t *testing.T, root string) string {
	t.Helper()
	private := filepath.Join(root, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(private, "activity.sqlite")
}

func TestHermesCollectCLIRootProfileWALIdempotenceAndNullableUsage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("HERMES_HOME", filepath.Join(root, "hermes"))
	native, _ := hermesCLISource(t, filepath.Join(root, "hermes"), ".")
	db := hermesCLIStore(t, root)
	first := hermesCLIRun(t, db)
	if first.State != "complete" || first.Harnesses[0].Sources != 1 || first.Harnesses[0].Observations != 1 || first.Summary == nil || first.Summary.Observations != 1 || first.Summary.UsageEvents != 0 {
		t.Fatalf("first report: %+v", first)
	}
	profile, _ := hermesCLISource(t, filepath.Join(root, "hermes", "profiles"), "synthetic")
	if _, err := native.Exec(`INSERT INTO messages VALUES(2,'native-private-session','assistant',1795626001,'native-private-uid','PRIVATE CONTENT'); INSERT INTO messages VALUES(3,'native-private-session','assistant',1795626001,'native-private-uid','PRIVATE CONTENT'); UPDATE sessions SET input_tokens=0,output_tokens=4,cache_read_tokens=2 WHERE id='native-private-session'`); err != nil {
		t.Fatal(err)
	}
	second := hermesCLIRun(t, db)
	if second.State != "complete" || second.Harnesses[0].Sources != 2 || second.Summary == nil || second.Summary.Observations != 3 || second.Summary.UsageEvents != 1 || second.Summary.Sessions != 2 {
		t.Fatalf("root/profile and late WAL report: %+v summary=%+v", second.Harnesses[0], second.Summary)
	}
	if _, err := profile.Exec(`UPDATE sessions SET input_tokens=0,cache_write_tokens=0 WHERE id='native-private-session'`); err != nil {
		t.Fatal(err)
	}
	third := hermesCLIRun(t, db)
	if third.State != "complete" || third.Summary.UsageEvents != 2 || third.Summary.Observations != 3 || third.Harnesses[0].UsageEvents != 1 {
		t.Fatalf("nullable zero usage report: %+v summary=%+v", third.Harnesses[0], third.Summary)
	}
	if _, err := native.Exec(`UPDATE sessions SET last_activity_at=1795626010,input_tokens=7,output_tokens=NULL WHERE id='native-private-session'; UPDATE messages SET role='tool' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	updated := hermesCLIRun(t, db)
	if updated.State != "complete" || updated.Summary.Observations != 3 || updated.Summary.UsageEvents != 2 {
		t.Fatalf("updated snapshot report: %+v", updated)
	}
	again := hermesCLIRun(t, db)
	if again.State != "complete" || again.Summary.Observations != 3 || again.Summary.UsageEvents != 2 || again.Harnesses[0].Observations != 0 || again.Harnesses[0].UsageEvents != 0 {
		t.Fatalf("store reopen/idempotence report: %+v", again)
	}
	stored, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	rows, err := stored.Query(`SELECT timestamp_ms,input_tokens,output_tokens,cache_write_tokens FROM usage_events ORDER BY timestamp_ms`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var nullTime, zeroInput, zeroOutput, zeroWrite, updatedTime, updatedInput, updatedOutput, updatedWrite sql.NullInt64
	if !rows.Next() || rows.Scan(&nullTime, &zeroInput, &zeroOutput, &zeroWrite) != nil || nullTime.Valid || !zeroInput.Valid || zeroInput.Int64 != 0 || !zeroWrite.Valid || zeroWrite.Int64 != 0 {
		t.Fatal("unknown timestamp or known-zero counters were not preserved")
	}
	if !rows.Next() || rows.Scan(&updatedTime, &updatedInput, &updatedOutput, &updatedWrite) != nil || !updatedTime.Valid || !updatedInput.Valid || updatedInput.Int64 != 7 || updatedOutput.Valid || rows.Next() || rows.Err() != nil {
		t.Fatal("late session usage update or nullable counter was not preserved")
	}
}

func TestHermesCollectCLIFailClosedMissingAndReappearance(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	hermes := filepath.Join(root, "hermes")
	t.Setenv("HERMES_HOME", hermes)
	native, source := hermesCLISource(t, hermes, ".")
	db := hermesCLIStore(t, root)
	if first := hermesCLIRun(t, db); first.State != "complete" || first.Summary.Observations != 1 {
		t.Fatalf("initial report: %+v", first)
	}
	if _, err := native.Exec(`UPDATE messages SET session_id='' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	bad := hermesCLIRun(t, db)
	if bad.State != "partial" || bad.Harnesses[0].ErrorCode != "invalid_data" || bad.Harnesses[0].Missing != 0 || bad.Summary.Observations != 1 || !bad.Summary.Partial || bad.Summary.Outcomes[0].Status != "partial" {
		t.Fatalf("malformed source report: %+v", bad)
	}
	if _, err := native.Exec(`UPDATE messages SET session_id='native-private-session' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if fixed := hermesCLIRun(t, db); fixed.State != "complete" || fixed.Summary.Observations != 1 {
		t.Fatalf("repaired source report: %+v", fixed)
	}
	moved := filepath.Join(root, "hidden-hermes")
	if err := os.Rename(hermes, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hermes, []byte("PRIVATE CONTENT"), 0600); err != nil {
		t.Fatal(err)
	}
	failed := hermesCLIRun(t, db)
	if failed.State != "partial" || failed.Harnesses[0].ErrorCode != "discovery" || failed.Harnesses[0].Missing != 0 || failed.Summary.Observations != 1 || failed.Summary.Outcomes[0].Status != "complete" {
		t.Fatalf("failed discovery report: %+v", failed)
	}
	if err := os.Remove(hermes); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, hermes); err != nil {
		t.Fatal(err)
	}
	if err := native.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	missing := hermesCLIRun(t, db)
	if missing.State != "unavailable" || missing.Harnesses[0].Missing != 1 || missing.Summary.Observations != 1 || missing.Summary.Outcomes[0].Status != "missing" || !missing.Summary.Partial {
		t.Fatalf("empty exhaustive discovery report: %+v", missing)
	}
	if again := hermesCLIRun(t, db); again.Harnesses[0].Missing != 0 || again.Summary.Observations != 1 {
		t.Fatalf("repeated absence report: %+v", again)
	}
	returned, _ := hermesCLISource(t, hermes, ".")
	_ = returned
	if recovered := hermesCLIRun(t, db); recovered.State != "complete" || recovered.Summary.Observations != 1 || !recovered.Summary.Complete {
		t.Fatalf("reappeared source report: %+v", recovered)
	}
}
