package activitycollect

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestHermesUnchangedSnapshotPreservesPublishedRowIDs(t *testing.T) {
	s, db, src, storage := hermesFixture(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO sessions(id,input_tokens) VALUES('private-session',7)`); err != nil {
		t.Fatal(err)
	}
	hermesInsert(t, db, 1, "private-session", "copy")
	first, err := CollectHermes(ctx, s, src)
	if err != nil || first.Observations != 1 || first.UsageEvents != 1 {
		t.Fatalf("initial: %+v %v", first, err)
	}
	base := hermesCursor(t, s, src)
	stored, err := sql.Open("sqlite", storage)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	var obsID, usageID int64
	if err := stored.QueryRow(`SELECT rowid FROM observations`).Scan(&obsID); err != nil {
		t.Fatal(err)
	}
	if err := stored.QueryRow(`SELECT rowid FROM usage_events`).Scan(&usageID); err != nil {
		t.Fatal(err)
	}
	// Rowids can be reused after DELETE; a guard proves no published delete ran.
	for _, query := range []string{
		`CREATE TRIGGER forbid_unchanged_observation_delete BEFORE DELETE ON observations BEGIN SELECT RAISE(FAIL,'published observation rewritten'); END`,
		`CREATE TRIGGER forbid_unchanged_usage_delete BEFORE DELETE ON usage_events BEGIN SELECT RAISE(FAIL,'published usage rewritten'); END`,
	} {
		if _, err := stored.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	check := func(label string) {
		t.Helper()
		got := hermesCursor(t, s, src)
		if got != base {
			t.Fatalf("%s cursor %+v", label, got)
		}
		var obs, usage int64
		if err := stored.QueryRow(`SELECT rowid FROM observations`).Scan(&obs); err != nil {
			t.Fatal(err)
		}
		if err := stored.QueryRow(`SELECT rowid FROM usage_events`).Scan(&usage); err != nil {
			t.Fatal(err)
		}
		if obs != obsID || usage != usageID {
			t.Fatalf("%s rows replaced: %d/%d -> %d/%d", label, obsID, usageID, obs, usage)
		}
		if got := summary(t, s); got.Observations != 1 || got.UsageEvents != 1 || !got.Complete {
			t.Fatalf("%s summary %+v", label, got)
		}
		id := mustHermesID(t, s, src)
		if _, ok, err := s.Stage(ctx, id); err != nil || ok {
			t.Fatalf("%s private stage: %v %v", label, ok, err)
		}
	}
	run := func(label string) {
		t.Helper()
		out, err := CollectHermes(ctx, s, src)
		if err != nil || out.Status != "complete" || out.Observations != 0 || out.UsageEvents != 0 {
			t.Fatalf("%s unchanged: %+v %v", label, out, err)
		}
		check(label)
	}
	run("repeat")
	for _, status := range []string{"missing", "partial"} {
		previous := base
		previous.Status = status
		id := mustHermesID(t, s, src)
		if err := s.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "hermes", Type: "sqlite", CursorState: previous}, Expected: &base, Outcome: activitystore.ScanOutcome{Status: status, ErrorCount: 1, ErrorCode: "unknown"}}); err != nil {
			t.Fatal(err)
		}
		run(status)
	}
	// A same-size WAL update still changes normalized evidence and requires replacement.
	for _, query := range []string{`DROP TRIGGER forbid_unchanged_observation_delete`, `DROP TRIGGER forbid_unchanged_usage_delete`} {
		if _, err := stored.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE messages SET role='tool' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	out, err := CollectHermes(ctx, s, src)
	if err != nil || out.Status != "complete" || out.Observations != 1 || out.UsageEvents != 1 {
		t.Fatalf("changed WAL: %+v %v", out, err)
	}
	if got := hermesCursor(t, s, src); got.Generation != base.Generation+1 {
		t.Fatalf("changed WAL generation %+v", got)
	}
}

func TestHermesMessageOwnerChangeReplacesUnchangedSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		copies bool
	}{
		{name: "one message"},
		{name: "copied UID first owner changes", copies: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, src, storage := hermesFixture(t)
			ctx := context.Background()
			for _, session := range []string{"private-A", "private-B"} {
				if _, err := db.Exec(`INSERT INTO sessions(id) VALUES(?)`, session); err != nil {
					t.Fatal(err)
				}
			}
			hermesInsert(t, db, 1, "private-A", "private-copy")
			if tc.copies {
				hermesInsert(t, db, 2, "private-B", "private-copy")
			}
			stored, err := sql.Open("sqlite", storage)
			if err != nil {
				t.Fatal(err)
			}
			defer stored.Close()
			owner := func() string {
				t.Helper()
				var got string
				if err := stored.QueryRow(`SELECT session_id FROM observations WHERE source_id=? AND kind='message'`, mustHermesID(t, s, src)).Scan(&got); err != nil {
					t.Fatal(err)
				}
				return got
			}
			collect := func(want int) {
				t.Helper()
				out, err := CollectHermes(ctx, s, src)
				if err != nil || out.Status != "complete" || out.Observations != want || summary(t, s).Observations != 1 {
					t.Fatalf("collect: %+v %v %+v", out, err, summary(t, s))
				}
			}
			collect(1)
			base := hermesCursor(t, s, src)
			first := s.ScopedID("session", "hermes", mustHermesID(t, s, src), "private-A")
			second := s.ScopedID("session", "hermes", mustHermesID(t, s, src), "private-B")
			if got := owner(); got != first {
				t.Fatalf("initial owner %q", got)
			}
			collect(0)
			if got := hermesCursor(t, s, src); got.Generation != base.Generation {
				t.Fatalf("unchanged generation: %+v", got)
			}
			if _, err := db.Exec(`UPDATE messages SET session_id='private-B' WHERE id=1`); err != nil {
				t.Fatal(err)
			}
			if tc.copies {
				if _, err := db.Exec(`UPDATE messages SET session_id='private-A' WHERE id=2`); err != nil {
					t.Fatal(err)
				}
			}
			collect(1)
			if got := owner(); got != second {
				t.Fatalf("changed canonical owner %q, want %q", got, second)
			}
			if got := hermesCursor(t, s, src); got.Generation != base.Generation+1 {
				t.Fatalf("owner change generation: %+v", got)
			}
			collect(0)
			if got := hermesCursor(t, s, src); got.Generation != base.Generation+1 || owner() != second {
				t.Fatalf("repeat changed owner: %+v", got)
			}
		})
	}
}

func TestHermesUnchangedConflictReportsPartialUnknown(t *testing.T) {
	s, db, src, _ := hermesFixture(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`); err != nil {
		t.Fatal(err)
	}
	hermesInsert(t, db, 1, "private-session", "")
	if _, err := CollectHermes(ctx, s, src); err != nil {
		t.Fatal(err)
	}
	base := hermesCursor(t, s, src)
	id := mustHermesID(t, s, src)
	changed := false
	out, err := collectHermesWithHooks(ctx, s, src, func(ctx context.Context, path string, info func(ai.LocalHermesSnapshotInfo) error, messages func([]ai.LocalHermesRow) error, sessions func([]ai.LocalHermesSessionRow) error) error {
		return ai.StreamLocalHermesSnapshotWithInfo(ctx, path, info, messages, func(rows []ai.LocalHermesSessionRow) error {
			if err := sessions(rows); err != nil {
				return err
			}
			if !changed {
				changed = true
				concurrent := base
				concurrent.Status = "missing"
				if err := s.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "hermes", Type: "sqlite", CursorState: concurrent}, Expected: &base, Outcome: activitystore.ScanOutcome{Status: "missing"}}); err != nil {
					return err
				}
			}
			return nil
		})
	}, nil)
	if !changed {
		t.Fatal("hook not exercised")
	}
	if err == nil || out.Status != "partial" || out.ErrorCode != "unknown" || out.Observations != 0 {
		t.Fatalf("conflict %+v %v", out, err)
	}
	if got := hermesCursor(t, s, src); got.Generation != base.Generation || got.Status != "missing" {
		t.Fatalf("concurrent source overwritten: %+v", got)
	}
}
