package activitycollect

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

func hermesFixture(t *testing.T) (*activitystore.Store, *sql.DB, ai.LocalActivitySource, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	storage := filepath.Join(dir, "activity.db")
	s, e := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Join(dir, "config"), DBPath: storage})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	path := filepath.Join(dir, "state.db")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", `CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,timestamp REAL,message_uid TEXT,content TEXT)`, `CREATE TABLE sessions(id TEXT PRIMARY KEY,started_at REAL,ended_at REAL,last_activity_at REAL,input_tokens INTEGER,cache_write_tokens INTEGER,cache_read_tokens INTEGER,output_tokens INTEGER,reasoning_tokens INTEGER)`} {
		if _, e = db.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	return s, db, ai.LocalActivitySource{Harness: "hermes", Type: "sqlite", Path: path}, storage
}
func hermesInsert(t *testing.T, db *sql.DB, id int, session, uid string) {
	t.Helper()
	if _, e := db.Exec(`INSERT INTO messages VALUES(?,?, 'assistant',1795626000,?,'PRIVATE CONTENT')`, id, session, uid); e != nil {
		t.Fatal(e)
	}
}
func hermesCursor(t *testing.T, s *activitystore.Store, src ai.LocalActivitySource) activitystore.CursorState {
	t.Helper()
	id, _ := s.SourceID("hermes", "sqlite", src.Path)
	c, ok, e := s.Cursor(context.Background(), id)
	if !ok || e != nil {
		t.Fatalf("cursor %v %v", ok, e)
	}
	return c
}
func TestHermesPinnedSnapshotReplaceAndPrivateStage(t *testing.T) {
	s, db, src, storage := hermesFixture(t)
	if _, e := db.Exec(`INSERT INTO sessions VALUES('private-session',NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL)`); e != nil {
		t.Fatal(e)
	}
	hermesInsert(t, db, 1, "private-session", "copy")
	hermesInsert(t, db, 2, "private-session", "copy")
	out, e := CollectHermes(context.Background(), s, src)
	if e != nil || out.Status != "complete" || out.Observations != 1 || summary(t, s).Observations != 1 || summary(t, s).UsageEvents != 0 {
		t.Fatalf("first %+v %v %+v", out, e, summary(t, s))
	}
	first := hermesCursor(t, s, src)
	if first.Offset != first.SourceSize || first.SourceIdentity == "" {
		t.Fatalf("cursor %+v", first)
	}
	var physical ai.LocalHermesSnapshotInfo
	if e := ai.StreamLocalHermesSnapshotWithInfo(context.Background(), src.Path, func(v ai.LocalHermesSnapshotInfo) error { physical = v; return nil }, nil, nil); e != nil {
		t.Fatal(e)
	}
	if first.SourceIdentity == physical.SourceIdentity || first.SourceIdentity != s.ScopedID("hermes-file", physical.SourceIdentity) {
		t.Fatal("physical identity not privately keyed")
	}
	for i := 3; i <= 260; i++ {
		hermesInsert(t, db, i, "private-session", "")
	}
	if _, e = db.Exec(`UPDATE sessions SET input_tokens=10,cache_read_tokens=3,output_tokens=4,reasoning_tokens=2 WHERE id='private-session'`); e != nil {
		t.Fatal(e)
	}
	pages := 0
	outcome, e := collectHermesWithHooks(context.Background(), s, src, ai.StreamLocalHermesSnapshotWithInfo, func() {
		pages++
		if pages == 1 {
			if _, e := db.Exec(`UPDATE messages SET role='tool' WHERE id=1`); e != nil {
				t.Fatal(e)
			}
		}
	})
	if e != nil || outcome.Status != "complete" || outcome.Observations != 259 || outcome.UsageEvents != 1 {
		t.Fatalf("second %+v %v", outcome, e)
	}
	if summary(t, s).Observations != 259 || summary(t, s).UsageEvents != 1 {
		t.Fatalf("published %+v", summary(t, s))
	}
	if hermesCursor(t, s, src).Generation <= first.Generation {
		t.Fatal("generation did not advance")
	}
	raw, e := os.ReadFile(storage)
	if e != nil {
		t.Fatal(e)
	}
	for _, secret := range []string{"private-session", "copy", "PRIVATE CONTENT", src.Path} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("source data persisted")
		}
	}
}
func TestHermesInterruptedStageRestartAndCAS(t *testing.T) {
	s, db, src, _ := hermesFixture(t)
	db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`)
	for i := 1; i <= 258; i++ {
		hermesInsert(t, db, i, "private-session", "")
	}
	if _, e := CollectHermes(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	prior := hermesCursor(t, s, src)
	if _, e := db.Exec(`DELETE FROM messages WHERE id>1`); e != nil {
		t.Fatal(e)
	}
	for i := 2; i <= 258; i++ {
		hermesInsert(t, db, i, "private-session", "")
	}
	stopped := errors.New("injected")
	n := 0
	out, e := collectHermesWithHooks(context.Background(), s, src, func(ctx context.Context, path string, info func(ai.LocalHermesSnapshotInfo) error, m func([]ai.LocalHermesRow) error, se func([]ai.LocalHermesSessionRow) error) error {
		return ai.StreamLocalHermesSnapshotWithInfo(ctx, path, info, func(p []ai.LocalHermesRow) error {
			n++
			if n == 2 {
				id, _ := s.SourceID("hermes", "sqlite", src.Path)
				st, ok, stageErr := s.Stage(ctx, id)
				if stageErr != nil || !ok || st.EOF || summary(t, s).Observations != 258 {
					t.Fatalf("private stage %v %v %+v", ok, stageErr, st)
				}
				return stopped
			}
			return m(p)
		}, se)
	}, nil)
	if e == nil || out.Status != "partial" || summary(t, s).Observations != 258 {
		t.Fatalf("partial %+v %v", out, e)
	}
	after := hermesCursor(t, s, src)
	if after.Generation != prior.Generation || after.Offset != prior.Offset || after.SourceIdentity != prior.SourceIdentity {
		t.Fatalf("advanced %+v %+v", prior, after)
	}
	repaired, e := CollectHermes(context.Background(), s, src)
	if e != nil || repaired.Observations != 0 || summary(t, s).Observations != 258 {
		t.Fatalf("repair %+v %v", repaired, e)
	}
}
func TestHermesEmptyAndUnknownTimes(t *testing.T) {
	s, db, src, storage := hermesFixture(t)
	out, e := CollectHermes(context.Background(), s, src)
	if e != nil || out.Status != "complete" || out.Observations != 0 {
		t.Fatalf("empty %+v %v", out, e)
	}
	if _, e = db.Exec(`INSERT INTO sessions(id,input_tokens) VALUES('private-session',0)`); e != nil {
		t.Fatal(e)
	}
	out, e = CollectHermes(context.Background(), s, src)
	if e != nil || out.UsageEvents != 1 || summary(t, s).Sessions != 1 {
		t.Fatalf("nullable %+v %v", out, e)
	}
	db2, e := sql.Open("sqlite", storage)
	if e != nil {
		t.Fatal(e)
	}
	defer db2.Close()
	var stamp sql.NullInt64
	var input int64
	if e = db2.QueryRow(`SELECT timestamp_ms,input_tokens FROM usage_events`).Scan(&stamp, &input); e != nil || stamp.Valid || input != 0 {
		t.Fatalf("timestamp fabricated %v %v %v", stamp, input, e)
	}
}
