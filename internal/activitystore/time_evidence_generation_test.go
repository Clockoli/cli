//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"
)

func TestTimeEvidenceRejectsVerifiedCursorAfterSameSessionReplacement(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	id, err := s.SourceID("codex", "jsonl", "synthetic-cursor-race")
	if err != nil {
		t.Fatal(err)
	}
	b := batch(id)
	b.Source.Harness = "codex"
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	verified, present, err := s.Cursor(ctx, id)
	if err != nil || !present {
		t.Fatalf("verified cursor unavailable: %v", err)
	}
	replacement := batch(id)
	replacement.Source.Harness = "codex"
	replacement.Source.Generation = verified.Generation + 1
	replacement.Expected = &verified
	replacement.Replace = true
	if err := s.Apply(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, id, b.Sessions[0].ID, &verified, 100, "acme/project", "1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("replaced source accepted stale verified cursor: %v", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM time_source_evidence WHERE source_id=?`, id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale evidence persisted: count=%d err=%v", count, err)
	}
	current, present, err := s.Cursor(ctx, id)
	if err != nil || !present || current != replacement.Source.CursorState {
		t.Fatalf("rejected write changed replacement cursor: %+v %v", current, err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, id, b.Sessions[0].ID, &current, 100, "acme/project", "1"); err != nil {
		t.Fatalf("current verified cursor rejected: %v", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM time_source_evidence WHERE source_id=? AND generation=?`, id, current.Generation).Scan(&count); err != nil || count != 1 {
		t.Fatalf("current evidence absent: count=%d err=%v", count, err)
	}
}

func TestTimeEvidenceRejectsEveryStaleCursorFieldWithoutMutation(t *testing.T) {
	for _, field := range []string{"generation", "offset", "fingerprint", "source_identity", "source_size", "status"} {
		t.Run(field, func(t *testing.T) {
			s, _, _ := fixture(t)
			ctx := context.Background()
			id, err := s.SourceID("codex", "jsonl", "synthetic-field-"+field)
			if err != nil {
				t.Fatal(err)
			}
			b := batch(id)
			b.Source.Harness = "codex"
			if err := s.Apply(ctx, b); err != nil {
				t.Fatal(err)
			}
			verified, present, err := s.Cursor(ctx, id)
			if err != nil || !present {
				t.Fatalf("cursor unavailable: %v", err)
			}
			stale := verified
			switch field {
			case "generation":
				stale.Generation++
			case "offset":
				stale.Offset--
			case "fingerprint":
				stale.Fingerprint = s.ScopedID("synthetic", field)
			case "source_identity":
				stale.SourceIdentity = s.ScopedID("synthetic", field)
			case "source_size":
				stale.SourceSize++
			case "status":
				stale.Status = "partial"
			}
			if err := s.UpsertTimeSourceEvidence(ctx, id, b.Sessions[0].ID, &stale, 100, "acme/project", "1"); !errors.Is(err, ErrConflict) {
				t.Fatalf("stale %s accepted: %v", field, err)
			}
			var count int
			if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM time_source_evidence WHERE source_id=?`, id).Scan(&count); err != nil || count != 0 {
				t.Fatalf("stale evidence persisted: count=%d err=%v", count, err)
			}
			current, present, err := s.Cursor(ctx, id)
			if err != nil || !present || current != verified {
				t.Fatalf("rejected write changed cursor: %+v %v", current, err)
			}
		})
	}
}

func TestSourceReplacementInvalidatesSameTimestampStructuredCandidates(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	id, err := s.SourceID("codex", "jsonl", "synthetic-generation-change")
	if err != nil {
		t.Fatal(err)
	}
	b := batch(id)
	b.Source.Harness = "codex"
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportTime(ctx, "repo-1", "human", "actor", []TimeEntryInput{timeInput("record", 100, 200)}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTimeSourceEvidence(ctx, id, b.Sessions[0].ID, verifiedEvidenceCursor(t, s, id), 100, "acme/project", "1"); err != nil {
		t.Fatal(err)
	}
	drainSourceTime(t, s)
	before, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(before.Candidates) != 1 || before.Candidates[0].Confidence != "medium" {
		t.Fatalf("structured candidate not established: %+v %v", before, err)
	}
	var usageBefore int
	if err := s.db.QueryRow(`SELECT count(*) FROM usage_events`).Scan(&usageBefore); err != nil {
		t.Fatal(err)
	}
	replaced := batch(id)
	replaced.Source.Harness = "codex"
	replaced.Expected = &b.Source.CursorState
	replaced.Source.Generation++
	replaced.Replace = true
	if err := s.Apply(ctx, replaced); err != nil {
		t.Fatal(err)
	}
	needed, err := s.TimeSourceEvidenceNeeded(ctx, id, 100, 200)
	if err != nil || !needed {
		t.Fatalf("new source generation not selected: %v %v", needed, err)
	}
	drainSourceTime(t, s)
	after, err := s.ExplainTime(ctx, b.Observations[0].ID)
	if err != nil || len(after.Candidates) != 1 || after.Candidates[0].Confidence != "low" || after.Candidates[0].Method != "temporal_overlap" {
		t.Fatalf("candidate outlived its source generation: %+v %v", after, err)
	}
	var usageAfter int
	if err := s.db.QueryRow(`SELECT count(*) FROM usage_events`).Scan(&usageAfter); err != nil || usageAfter != usageBefore {
		t.Fatalf("source generation changed usage accounting: %d -> %d (%v)", usageBefore, usageAfter, err)
	}
}
