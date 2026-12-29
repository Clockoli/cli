//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func TestApplySameCursorInvalidatesStageWithoutLosingNewEvidence(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	original := batch(id)
	if err := s.Apply(ctx, original); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	replacement := batch(id)
	replacement.Source.Generation++
	replacement.Source.Offset = 80
	replacement.Source.SourceSize = 80
	replacement.Observations[0].ID = strings.Repeat("1", 64)
	replacement.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: replacement, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)

	// A new live observation can be appended at the *same* cursor as the
	// stage base. Cursor CAS alone cannot detect this write.
	live := Batch{Source: original.Source, Expected: &base, Outcome: original.Outcome,
		Observations: []Observation{{ID: strings.Repeat("3", 64), SessionID: original.Sessions[0].ID,
			TurnID: original.Turns[0].ID, Kind: "turn_end", TimestampMS: 150}}}
	if err := s.Apply(ctx, live); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Stage(ctx, id); err != nil || ok {
		t.Fatalf("live write left a promotable stage: %v %v", ok, err)
	}
	if err := s.PromoteStage(ctx, stage); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale promotion: %v", err)
	}
	if got, ok, err := s.Cursor(ctx, id); err != nil || !ok || got != base {
		t.Fatalf("live cursor changed: %+v %v", got, err)
	}
	for _, observation := range []string{original.Observations[0].ID, live.Observations[0].ID} {
		var n int
		if err := s.db.QueryRow(`SELECT count(*) FROM observations WHERE id=?`, observation).Scan(&n); err != nil || n != 1 {
			t.Fatalf("live observation lost: %d %v", n, err)
		}
	}
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: replacement, EOF: true}); err != nil {
		t.Fatalf("new stage at unchanged cursor: %v", err)
	}
	newStage, ok, err := s.Stage(ctx, id)
	if err != nil || !ok || newStage.Revision <= stage.Revision {
		t.Fatalf("stale handle reused: %+v %v", newStage, err)
	}
	if err := s.PromoteStage(ctx, stage); !errors.Is(err, ErrConflict) {
		t.Fatalf("old handle promoted new stage: %v", err)
	}
}

func TestFailedApplyKeepsStageAndPublishedEvidence(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	original := batch(id)
	if err := s.Apply(ctx, original); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	replacement := batch(id)
	replacement.Source.Generation++
	replacement.Source.Offset = 80
	replacement.Source.SourceSize = 80
	replacement.Observations[0].ID = strings.Repeat("1", 64)
	replacement.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: replacement, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	if _, err := s.db.Exec(`CREATE TRIGGER reject_apply BEFORE INSERT ON observations BEGIN SELECT RAISE(FAIL,'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	live := Batch{Source: original.Source, Expected: &base, Outcome: original.Outcome,
		Observations: []Observation{{ID: strings.Repeat("3", 64), SessionID: original.Sessions[0].ID, TurnID: original.Turns[0].ID, Kind: "message", TimestampMS: 150}}}
	if err := s.Apply(ctx, live); err == nil {
		t.Fatal("synthetic failure accepted")
	}
	if got, ok, err := s.Stage(ctx, id); err != nil || !ok || got != stage {
		t.Fatalf("failed apply invalidated stage: %+v %v", got, err)
	}
	if got := counts(t, s); got[3] != 1 {
		t.Fatalf("failed apply published evidence: %v", got)
	}
}

func TestStageEvidenceIDCannotReparentAcrossBatches(t *testing.T) {
	for _, which := range []string{"observation", "usage"} {
		for _, change := range []string{"session-and-turn", "turn-only", "remove-turn"} {
			t.Run(which+"/"+change, func(t *testing.T) {
				s, _, id := fixture(t)
				ctx := context.Background()
				original := batch(id)
				if err := s.Apply(ctx, original); err != nil {
					t.Fatal(err)
				}
				base, _, _ := s.Cursor(ctx, id)
				replacement := batch(id)
				replacement.Source.Generation++
				replacement.Source.Offset = 10
				replacement.Source.Status = "partial"
				replacement.Source.SourceSize = 80
				replacement.Outcome.Status = "partial"
				replacement.Observations[0].ID = strings.Repeat("1", 64)
				replacement.Usage[0].ID = strings.Repeat("2", 64)
				if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: replacement}); err != nil {
					t.Fatal(err)
				}
				stage, _, _ := s.Stage(ctx, id)
				advance := Batch{Source: replacement.Source, Outcome: ScanOutcome{Status: "complete"}}
				advance.Source.Offset = 80
				advance.Source.Status = "complete"
				newSession, newTurn := strings.Repeat("4", 64), strings.Repeat("5", 64)
				if change != "session-and-turn" {
					newSession = original.Sessions[0].ID
				}
				if change == "remove-turn" {
					newTurn = ""
				}
				if which == "observation" {
					advance.Observations = []Observation{{ID: replacement.Observations[0].ID, SessionID: newSession, TurnID: newTurn, Kind: "turn_end", TimestampMS: 200}}
				} else {
					advance.Usage = []UsageEvent{{ID: replacement.Usage[0].ID, SessionID: newSession, TurnID: newTurn, TimestampMS: 200, Semantics: "delta", ScopeID: strings.Repeat("7", 64), ScopeKind: "session"}}
				}
				if err := s.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: advance, EOF: true}); !errors.Is(err, ErrConflict) {
					t.Fatalf("reparented staged %s: %v", which, err)
				}
				if got, ok, err := s.Stage(ctx, id); err != nil || !ok || got != stage {
					t.Fatalf("rejected reparent changed stage: %+v %v", got, err)
				}
				for _, tc := range []struct{ table, parent string }{{"stage_sessions", strings.Repeat("4", 64)}, {"stage_turns", strings.Repeat("5", 64)}} {
					var n int
					if err := s.db.QueryRow(`SELECT count(*) FROM `+tc.table+` WHERE source_id=? AND id=?`, id, tc.parent).Scan(&n); err != nil || n != 0 {
						t.Fatalf("rejected reparent left %s: %d %v", tc.table, n, err)
					}
				}
				var session, turn string
				table, evidenceID := "stage_observations", replacement.Observations[0].ID
				if which == "usage" {
					table, evidenceID = "stage_usage", replacement.Usage[0].ID
				}
				if err := s.db.QueryRow(`SELECT session_id,turn_id FROM `+table+` WHERE source_id=? AND id=?`, id, evidenceID).Scan(&session, &turn); err != nil || session != original.Sessions[0].ID || turn != original.Turns[0].ID {
					t.Fatalf("staged parent changed: %v", err)
				}
				if got := counts(t, s); got[3] != 1 || got[4] != 1 {
					t.Fatalf("published evidence changed: %v", got)
				}
			})
		}
	}
}

func TestV6IndexesAndMigrationAtomicity(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	original := batch(id)
	if err := s.Apply(ctx, original); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	replacement := batch(id)
	replacement.Source.Generation++
	replacement.Source.Offset = 80
	replacement.Source.SourceSize = 80
	replacement.Observations[0].ID = strings.Repeat("1", 64)
	replacement.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: replacement, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	for _, index := range []string{"idx_observations_time", "idx_source_turns_turn_id", "idx_source_sessions_session_id", "idx_observations_turn_id", "idx_observations_session_id"} {
		if _, err := s.db.Exec(`DROP INDEX IF EXISTS ` + index); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`PRAGMA user_version=5`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Failure after index DDL must roll back both DDL and version.
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE key_verifier SET verifier=? WHERE id=1`, strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if failed, err := Open(ctx, opts); err == nil {
		failed.Close()
		t.Fatal("corrupt verifier accepted")
	}
	db, err = sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	var version, n int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 5 {
		t.Fatalf("failed migration version: %d %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name LIKE 'idx_source_turns_turn_id'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("failed migration left index: %d %v", n, err)
	}
	if _, err := db.Exec(`UPDATE key_verifier SET verifier=? WHERE id=1`, s.ScopedID("activitystore-key-verifier")); err != nil {
		t.Fatal(err)
	}
	db.Close()
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("migration version: %d %v", version, err)
	}
	if got, ok, err := reopened.Stage(ctx, id); err != nil || !ok || got != stage {
		t.Fatalf("migration lost stage: %+v %v", got, err)
	}
	if got, ok, err := reopened.Cursor(ctx, id); err != nil || !ok || got != base {
		t.Fatalf("migration lost cursor: %+v %v", got, err)
	}
	if got := counts(t, reopened); got[3] != 1 || got[4] != 1 {
		t.Fatalf("migration lost live evidence: %v", got)
	}
	for _, tc := range []struct{ query, index string }{
		{`SELECT started_ms FROM source_turns WHERE turn_id=?`, "idx_source_turns_turn_id"},
		{`SELECT started_ms FROM source_sessions WHERE session_id=?`, "idx_source_sessions_session_id"},
		{`SELECT kind FROM observations WHERE turn_id=? AND kind IN ('turn_start','turn_end')`, "idx_observations_turn_id"},
		{`SELECT kind FROM observations WHERE session_id=? AND kind IN ('session_start','session_end')`, "idx_observations_session_id"},
	} {
		rows, err := reopened.db.Query(`EXPLAIN QUERY PLAN `+tc.query, id)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if !strings.Contains(plan.String(), tc.index) || strings.Contains(plan.String(), "SCAN ") {
			t.Errorf("unindexed reduction query %q: %s", tc.query, plan.String())
		}
	}
}
