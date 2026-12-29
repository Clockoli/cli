package activitycollect

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestHermesPhysicalUnchangedAppendEditAndRestart(t *testing.T) {
	s, db, src, storage := hermesFixture(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO sessions(id,input_tokens) VALUES('s',5)`); err != nil {
		t.Fatal(err)
	}
	hermesInsert(t, db, 1, "s", "copied")
	first, err := CollectHermes(ctx, s, src)
	if err != nil || first.Observations != 1 {
		t.Fatalf("first: %+v %v", first, err)
	}
	id := mustHermesID(t, s, src)
	stamp, ok, err := s.HermesPhysicalMarker(ctx, id, hermesCursor(t, s, src))
	if err != nil || !ok || stamp == "" {
		t.Fatalf("marker: %t %v", ok, err)
	}
	// The marker is invalid if the published cursor no longer matches this store.
	stale := hermesCursor(t, s, src)
	stale.Generation++
	if _, ok, err = s.HermesPhysicalMarker(ctx, id, stale); err != nil || ok {
		t.Fatalf("stale store cursor accepted: %t %v", ok, err)
	}
	// Compare the same stable source through the old full-stage path.
	start := time.Now()
	full, err := collectHermesWithHooks(ctx, s, src, ai.StreamLocalHermesSnapshotWithInfo, nil)
	t.Logf("synthetic unchanged full-stage baseline: %s", time.Since(start))
	if err != nil || full.Observations != 0 {
		t.Fatalf("full-stage baseline: %+v %v", full, err)
	}
	// An unchanged optimized run must not stage rows or publish a new generation.
	stored, err := sql.Open("sqlite", storage)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	if _, err = stored.Exec(`CREATE TRIGGER reject_stage BEFORE INSERT ON stage_observations BEGIN SELECT RAISE(ABORT,'must not stage'); END`); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	unchanged, err := CollectHermes(ctx, s, src)
	t.Logf("synthetic unchanged: %s", time.Since(start))
	if err != nil || unchanged.Observations != 0 || hermesCursor(t, s, src).Generation != 1 {
		t.Fatalf("unchanged: %+v %v", unchanged, err)
	}
	if _, err = stored.Exec(`DROP TRIGGER reject_stage`); err != nil {
		t.Fatal(err)
	}
	// A WAL update to an old row and a new high ID must both be observed.
	if _, err = db.Exec(`UPDATE messages SET role='tool' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE sessions SET input_tokens=9 WHERE id='s'`); err != nil {
		t.Fatal(err)
	}
	hermesInsert(t, db, 2, "s", "copied")
	start = time.Now()
	changed, err := CollectHermes(ctx, s, src)
	t.Logf("synthetic changed: %s", time.Since(start))
	if err != nil || changed.Observations != 2 || changed.UsageEvents != 1 {
		t.Fatalf("changed: %+v %v", changed, err)
	}
	var role string
	if err = stored.QueryRow(`SELECT role FROM observations WHERE id=?`, s.ScopedID("observation", id, "uid:copied", "tool", "1795626000000")).Scan(&role); err != nil || role != "tool" {
		t.Fatalf("earlier-row edit: %q %v", role, err)
	}
	// Restart the store: the marker must be present in this store, not an external file.
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: filepath.Join(filepath.Dir(storage), "config"), DBPath: storage})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	saved := hermesCursor(t, reopened, src)
	again, err := CollectHermes(ctx, reopened, src)
	if err != nil || again.Observations != 0 || hermesCursor(t, reopened, src).Generation != saved.Generation {
		t.Fatalf("restart: %+v %v", again, err)
	}
	// An update with no appended native ID still requires a full replacement.
	if _, err = db.Exec(`UPDATE messages SET role='user' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	updated, err := CollectHermes(ctx, reopened, src)
	if err != nil || updated.Observations != 2 || hermesCursor(t, reopened, src).Generation != saved.Generation+1 {
		t.Fatalf("WAL in-place edit: %+v %v", updated, err)
	}
	if err = stored.QueryRow(`SELECT role FROM observations WHERE id=?`, reopened.ScopedID("observation", id, "uid:copied", "user", "1795626000000")).Scan(&role); err != nil || role != "user" {
		t.Fatalf("WAL edit not published: %q %v", role, err)
	}
	latest := hermesCursor(t, reopened, src)
	if _, ok, err = reopened.HermesPhysicalMarker(ctx, id, latest); err != nil || !ok {
		t.Fatalf("latest marker: %t %v", ok, err)
	}
	// Even an identical source-row write invalidates the marker transactionally.
	if _, err = stored.Exec(`UPDATE sources SET status=status WHERE source_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, ok, err = reopened.HermesPhysicalMarker(ctx, id, latest); err != nil || ok {
		t.Fatalf("source write retained marker: %t %v", ok, err)
	}
}
