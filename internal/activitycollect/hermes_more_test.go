package activitycollect

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestHermesSourceReplacementAndLateFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		// SQLite's Windows handles deny deletion/replacement while a snapshot
		// is pinned. Post-close replacement and late read failures have separate
		// native tests; this in-flight rename is only possible on Unix.
		t.Skip("Windows cannot replace an open SQLite source")
	}
	s, db, src, _ := hermesFixture(t)
	db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`)
	for i := 1; i <= 257; i++ {
		hermesInsert(t, db, i, "private-session", "")
	}
	if _, e := CollectHermes(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	prior := hermesCursor(t, s, src)
	// Replace the pathname while the old pinned transaction is running. The
	// opened-main-file verification must reject it before EOF promotion.
	replacement := filepath.Join(filepath.Dir(src.Path), "replacement.db")
	other, e := sql.Open("sqlite", replacement)
	if e != nil {
		t.Fatal(e)
	}
	for _, q := range []string{`CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,timestamp REAL)`, `CREATE TABLE sessions(id TEXT PRIMARY KEY)`, `INSERT INTO sessions VALUES('other-private')`} {
		if _, e = other.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	other.Close()
	count := 0
	out, e := collectHermesWithHooks(context.Background(), s, src, ai.StreamLocalHermesSnapshotWithInfo, func() {
		count++
		if count == 1 {
			if err := os.Rename(replacement, src.Path); err != nil {
				t.Fatal(err)
			}
		}
	})
	if e == nil || out.Status != "partial" || summary(t, s).Observations != 257 {
		t.Fatalf("replacement %+v %v", out, e)
	}
	after := hermesCursor(t, s, src)
	if after.SourceIdentity != prior.SourceIdentity || after.Offset != prior.Offset || after.Generation != prior.Generation {
		t.Fatalf("published cursor changed %+v %+v", prior, after)
	}
	// Remove the old writer and its orphaned WAL before reading the new file.
	if e := db.Close(); e != nil {
		t.Fatal(e)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if e := os.Remove(src.Path + suffix); e != nil && !os.IsNotExist(e) {
			t.Fatal(e)
		}
	}
	repaired, e := CollectHermes(context.Background(), s, src)
	if e != nil || repaired.Observations != 0 || summary(t, s).Observations != 0 || hermesCursor(t, s, src).SourceIdentity == prior.SourceIdentity {
		t.Fatalf("new file %+v %v", repaired, e)
	}
}

func TestHermesFailedLastPageAndCASConflict(t *testing.T) {
	s, db, src, _ := hermesFixture(t)
	db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`)
	hermesInsert(t, db, 1, "private-session", "")
	if _, e := CollectHermes(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	prior := hermesCursor(t, s, src)
	hermesInsert(t, db, 2, "private-session", "")
	out, e := collectHermesWithHooks(context.Background(), s, src, func(ctx context.Context, p string, info func(ai.LocalHermesSnapshotInfo) error, m func([]ai.LocalHermesRow) error, se func([]ai.LocalHermesSessionRow) error) error {
		return ai.StreamLocalHermesSnapshotWithInfo(ctx, p, info, m, func(rows []ai.LocalHermesSessionRow) error { return errors.New("private-last-page-error") })
	}, nil)
	if e == nil || out.Status != "partial" || summary(t, s).Observations != 1 || hermesCursor(t, s, src).Generation != prior.Generation || strings.Contains(e.Error(), "private-last-page-error") {
		t.Fatalf("late failure %+v %v", out, e)
	}
	changed := hermesCursor(t, s, src)
	n := 0
	out, e = collectHermesWithHooks(context.Background(), s, src, ai.StreamLocalHermesSnapshotWithInfo, func() {
		n++
		if n == 1 {
			next := changed
			next.Status = "partial"
			err := s.Apply(context.Background(), activitystore.Batch{Source: activitystore.Source{ID: mustHermesID(t, s, src), Harness: "hermes", Type: "sqlite", CursorState: next}, Expected: &changed, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "io"}})
			if err != nil {
				t.Fatal(err)
			}
		}
	})
	if !errors.Is(e, activitystore.ErrConflict) || out.Observations != 0 || summary(t, s).Observations != 1 {
		t.Fatalf("CAS %+v %v", out, e)
	}
}
func mustHermesID(t *testing.T, s *activitystore.Store, src ai.LocalActivitySource) string {
	t.Helper()
	id, e := s.SourceID("hermes", "sqlite", src.Path)
	if e != nil {
		t.Fatal(e)
	}
	return id
}
