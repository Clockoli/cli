//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"
)

func TestApplyUnchangedEmptyBatchSkipsObservationSnapshot(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	initial := batch(source)
	initial.Source.Status = "partial"
	initial.Outcome.Status = "partial"
	if err := s.Apply(ctx, initial); err != nil {
		t.Fatal(err)
	}
	cursor, exists, err := s.Cursor(ctx, source)
	if err != nil || !exists {
		t.Fatalf("cursor: exists=%t err=%v", exists, err)
	}
	next := batch(source)
	next.Source.Generation = cursor.Generation + 1
	next.Source.Status = "partial"
	next.Outcome.Status = "partial"
	if err := s.RestartStage(ctx, StageBatch{Base: cursor, Batch: next}); err != nil {
		t.Fatal(err)
	}
	stage, staged, err := s.Stage(ctx, source)
	if err != nil || !staged {
		t.Fatalf("private stage: staged=%t err=%v", staged, err)
	}
	// The same private connection is used for the transaction. If Apply tries
	// to copy the unchanged observation history, CREATE TEMP TABLE will fail.
	if _, err := s.db.ExecContext(ctx, `CREATE TEMP TABLE source_observations_before(id TEXT)`); err != nil {
		t.Fatal(err)
	}
	defer s.db.ExecContext(ctx, `DROP TABLE source_observations_before`)
	unchanged := Batch{
		Source:   Source{ID: source, Harness: "hermes", Type: "jsonl", CursorState: cursor},
		Expected: &cursor,
		Outcome:  ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "io"},
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_outcome BEFORE UPDATE ON scan_outcomes WHEN NEW.error_code='io' BEGIN SELECT RAISE(FAIL,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(ctx, unchanged); err == nil {
		t.Fatal("outcome write failure accepted")
	}
	if got, ok, err := s.Stage(ctx, source); err != nil || !ok || got != stage {
		t.Fatalf("failed outcome write lost stage: staged=%t err=%v", ok, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_outcome`); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(ctx, unchanged); err != nil {
		t.Fatalf("unchanged cursor and evidence should not rescan: %v", err)
	}
	if _, staged, err := s.Stage(ctx, source); err != nil || staged {
		t.Fatalf("successful no-op must invalidate stage: staged=%t err=%v", staged, err)
	}
	got, exists, err := s.Cursor(ctx, source)
	if err != nil || !exists || got != cursor {
		t.Fatalf("cursor changed: exists=%t err=%v", exists, err)
	}
	var code string
	if err := s.db.QueryRowContext(ctx, `SELECT error_code FROM scan_outcomes WHERE source_id=?`, source).Scan(&code); err != nil || code != "io" {
		t.Fatalf("outcome not updated: code=%q err=%v", code, err)
	}
}
