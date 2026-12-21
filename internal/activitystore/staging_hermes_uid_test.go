//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestHermesStageCopiedUIDKeepsFirstOwnerWithoutOrphan(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	initial := batch(id)
	initial.Observations = nil
	initial.Usage = nil
	initial.Turns = nil
	initial.Source.Type = "sqlite"
	if err := s.Apply(ctx, initial); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	first := batch(id)
	first.Source.Type = "sqlite"
	first.Source.Generation = 2
	first.Source.Offset = 0
	first.Source.SourceSize = 42
	first.Source.Status = "partial"
	first.Outcome.Status = "partial"
	first.Usage = nil
	first.Turns = nil
	first.Observations = []Observation{{ID: strings.Repeat("f", 64), SessionID: first.Sessions[0].ID, Kind: "message", Role: "assistant", TimestampMS: 123}}
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: first}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	copy := first
	copy.Sessions = nil
	copy.Observations = []Observation{{ID: first.Observations[0].ID, SessionID: strings.Repeat("9", 64), Kind: "message", Role: "assistant", TimestampMS: 123}}
	if err := s.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: copy}); err != nil {
		t.Fatal(err)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT session_id FROM stage_observations WHERE source_id=? AND id=?`, id, first.Observations[0].ID).Scan(&owner); err != nil || owner != first.Observations[0].SessionID {
		t.Fatalf("owner %q %v", owner, err)
	}
	var orphan int
	if err := s.db.QueryRow(`SELECT count(*) FROM stage_sessions WHERE source_id=? AND id=?`, id, copy.Observations[0].SessionID).Scan(&orphan); err != nil || orphan != 0 {
		t.Fatalf("orphan %d %v", orphan, err)
	}
	stage, _, _ = s.Stage(ctx, id)
	conflict := copy
	conflict.Observations = []Observation{{ID: first.Observations[0].ID, SessionID: copy.Observations[0].SessionID, Kind: "message", Role: "tool", TimestampMS: 123}}
	if err := s.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: conflict}); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting identity accepted: %v", err)
	}
	nonMessage := copy
	nonMessage.Observations = []Observation{{ID: first.Observations[0].ID, SessionID: copy.Observations[0].SessionID, Kind: "session_start", TimestampMS: 123}}
	if err := s.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: nonMessage}); !errors.Is(err, ErrConflict) {
		t.Fatalf("non-message reparent accepted: %v", err)
	}
}
