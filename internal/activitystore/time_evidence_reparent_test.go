//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"
)

func TestAppendReparentSameTimestampInvalidatesStructuredCandidate(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	source, err := s.SourceID("codex", "jsonl", "synthetic-reparent")
	if err != nil {
		t.Fatal(err)
	}
	b := batch(source)
	b.Source.Harness = "codex"
	b.Observations[0].TimestampMS = 125
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportTime(ctx, "repo", "human", "actor", []TimeEntryInput{timeInput("record", 100, 200)}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, source, b.Sessions[0].ID, &b.Source.CursorState, 100, "acme/project", "1"); err != nil {
		t.Fatal(err)
	}
	drainSourceTime(t, s)
	before, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(before.Candidates) != 1 || before.Candidates[0].Confidence != "medium" {
		t.Fatalf("precondition missing: %+v %v", before, err)
	}

	newSession := s.ScopedID("session", "reparented")
	next := Batch{
		Source: Source{ID: source, Harness: "codex", Type: "jsonl", CursorState: CursorState{
			Generation: b.Source.Generation, Offset: b.Source.Offset + 1, SourceSize: b.Source.SourceSize + 1,
			Fingerprint: b.Source.Fingerprint, Status: "complete",
		}},
		Expected:     &b.Source.CursorState,
		Sessions:     []Session{{ID: newSession}},
		Observations: []Observation{{ID: b.Observations[0].ID, SessionID: newSession, Kind: "message", TimestampMS: 125}},
		Outcome:      ScanOutcome{Status: "complete"},
	}
	if err := s.Apply(ctx, next); err != nil {
		t.Fatalf("append reparent: %v", err)
	}
	pending, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(pending.Candidates) != 0 || pending.Status != "pending" {
		t.Fatalf("old source context remained visible: %+v %v", pending, err)
	}
	var queued int
	if err := s.db.QueryRow(`SELECT count(*) FROM time_ranges WHERE start_ms<=125 AND end_ms>125`).Scan(&queued); err != nil || queued == 0 {
		t.Fatalf("reparenting was not queued: %d %v", queued, err)
	}
	drainSourceTime(t, s)
	after, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(after.Candidates) != 1 || after.Candidates[0].Confidence != "low" || after.Candidates[0].Method != "temporal_overlap" {
		t.Fatalf("candidate was not re-evaluated in new session: %+v %v", after, err)
	}
}
