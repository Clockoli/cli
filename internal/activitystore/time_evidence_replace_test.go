//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"
)

func TestEnrichedSourceReplacementWithNewSession(t *testing.T) {
	for _, staged := range []bool{false, true} {
		name := "live"
		if staged {
			name = "staged"
		}
		t.Run(name, func(t *testing.T) {
			s, _, _ := fixture(t)
			ctx := context.Background()
			source, err := s.SourceID("codex", "jsonl", "synthetic-replacement-"+name)
			if err != nil {
				t.Fatal(err)
			}
			old := batch(source)
			old.Source.Harness = "codex"
			old.Observations[0].TimestampMS = 125
			removed := Observation{ID: s.ScopedID("observation", "removed", name), SessionID: old.Sessions[0].ID, Kind: "message", TimestampMS: 130}
			old.Observations = append(old.Observations, removed)
			if err := s.Apply(ctx, old); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ImportTime(ctx, "repo-1", "human", "actor", []TimeEntryInput{timeInput("record", 100, 200)}, true); err != nil {
				t.Fatal(err)
			}
			if err := s.UpsertTimeSourceEvidence(ctx, source, old.Sessions[0].ID, &old.Source.CursorState, 100, "acme/project", "1"); err != nil {
				t.Fatal(err)
			}
			drainSourceTime(t, s)
			before, err := s.ExplainTime(ctx, old.Observations[0].ID)
			if err != nil || len(before.Candidates) != 1 || before.Candidates[0].Confidence != "medium" {
				t.Fatalf("structured candidate missing: %+v %v", before, err)
			}
			if err := s.DecideTime(ctx, removed.ID, before.Candidates[0].TaskID, "reject"); err != nil {
				t.Fatal(err)
			}
			next := batch(source)
			next.Source.Harness = "codex"
			next.Source.Generation++
			next.Sessions[0].ID = s.ScopedID("session", "new", name)
			next.Turns[0].ID = s.ScopedID("turn", "new", name)
			next.Turns[0].SessionID = next.Sessions[0].ID
			next.Observations[0].SessionID = next.Sessions[0].ID
			next.Observations[0].TurnID = next.Turns[0].ID
			next.Observations[0].TimestampMS = 125 // Same key and time, but stale session context.
			next.Usage[0].ID = s.ScopedID("usage", "new", name)
			next.Usage[0].SessionID = next.Sessions[0].ID
			next.Usage[0].TurnID = next.Turns[0].ID
			if staged {
				if err := s.RestartStage(ctx, StageBatch{Base: old.Source.CursorState, Batch: next, EOF: true}); err != nil {
					t.Fatal(err)
				}
				stage, ok, err := s.Stage(ctx, source)
				if err != nil || !ok {
					t.Fatalf("stage missing: %v %v", ok, err)
				}
				if cursor, _, err := s.Cursor(ctx, source); err != nil || cursor != old.Source.CursorState {
					t.Fatalf("stage published partial cursor: %+v %v", cursor, err)
				}
				var evidence int
				if err := s.db.QueryRow(`SELECT count(*) FROM time_source_evidence WHERE source_id=? AND session_id=?`, source, old.Sessions[0].ID).Scan(&evidence); err != nil || evidence != 1 {
					t.Fatalf("stage altered published context: %d %v", evidence, err)
				}
				if err := s.PromoteStage(ctx, stage); err != nil {
					t.Fatalf("promote enriched replacement: %v", err)
				}
			} else {
				next.Expected = &old.Source.CursorState
				next.Replace = true
				if err := s.Apply(ctx, next); err != nil {
					t.Fatalf("apply enriched replacement: %v", err)
				}
			}
			if cursor, _, err := s.Cursor(ctx, source); err != nil || cursor != next.Source.CursorState {
				t.Fatalf("replacement not published: %+v %v", cursor, err)
			}
			for label, query := range map[string]string{
				"obsolete evidence":   `SELECT count(*) FROM time_source_evidence WHERE source_id=?`,
				"stale candidates":    `SELECT count(*) FROM time_candidates WHERE obs_id=?`,
				"stale assignments":   `SELECT count(*) FROM time_assignments WHERE obs_id=?`,
				"old session":         `SELECT count(*) FROM sessions WHERE id=?`,
				"removed observation": `SELECT count(*) FROM observations WHERE id=?`,
			} {
				arg := any(old.Observations[0].ID)
				switch label {
				case "obsolete evidence":
					arg = source
				case "old session":
					arg = old.Sessions[0].ID
				case "removed observation":
					arg = removed.ID
				}
				var count int
				if err := s.db.QueryRow(query, arg).Scan(&count); err != nil || count != 0 {
					t.Fatalf("%s remained: %d %v", label, count, err)
				}
			}
			var newSessions, decisions, queued int
			if err := s.db.QueryRow(`SELECT count(*) FROM sessions WHERE id=?`, next.Sessions[0].ID).Scan(&newSessions); err != nil || newSessions != 1 {
				t.Fatalf("new session missing: %d %v", newSessions, err)
			}
			if err := s.db.QueryRow(`SELECT count(*) FROM manual_decisions WHERE obs_id=? AND action='reject'`, removed.ID).Scan(&decisions); err != nil || decisions != 1 {
				t.Fatalf("manual decision lost: %d %v", decisions, err)
			}
			if err := s.db.QueryRow(`SELECT count(*) FROM time_ranges WHERE start_ms<=125 AND end_ms>125`).Scan(&queued); err != nil || queued == 0 {
				t.Fatalf("stale candidate not queued: %d %v", queued, err)
			}
		})
	}
}
