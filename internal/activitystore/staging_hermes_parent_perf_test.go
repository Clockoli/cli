//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkHermesStageParentPage(b *testing.B) {
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		ctx := context.Background()
		dir := b.TempDir()
		s, err := Open(ctx, Options{ConfigDir: filepath.Join(dir, "private"), DBPath: filepath.Join(dir, "private", "activity.sqlite")})
		if err != nil {
			b.Fatal(err)
		}
		id, err := s.SourceID("hermes", "sqlite", filepath.Join(dir, "synthetic-source"))
		if err != nil {
			b.Fatal(err)
		}
		initial := batch(id)
		initial.Source.Type = "sqlite"
		initial.Observations, initial.Usage, initial.Turns, initial.Sessions = nil, nil, nil, nil
		if err := s.Apply(ctx, initial); err != nil {
			b.Fatal(err)
		}
		base, _, err := s.Cursor(ctx, id)
		if err != nil {
			b.Fatal(err)
		}
		next := batch(id)
		next.Source.Type = "sqlite"
		next.Source.Generation = base.Generation + 1
		next.Source.SourceSize = 42
		next.Source.Status, next.Outcome.Status = "partial", "partial"
		next.Sessions, next.Turns, next.Usage = nil, nil, nil
		next.Observations = make([]Observation, 256)
		for j := range next.Observations {
			next.Observations[j] = Observation{ID: s.ScopedID("synthetic-message", fmt.Sprint(j)), SessionID: strings.Repeat("9", 64), Kind: "message", Role: "user", TimestampMS: int64(123 + j)}
		}
		b.StartTimer()
		if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next}); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		s.Close()
	}
}

func TestHermesStageReferencesOneParentPerPage(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	initial := batch(id)
	initial.Source.Type = "sqlite"
	initial.Observations = nil
	initial.Usage = nil
	initial.Turns = nil
	initial.Sessions = nil
	if err := s.Apply(ctx, initial); err != nil {
		t.Fatal(err)
	}
	base, _, err := s.Cursor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// Reject redundant SQL parent attempts within this page, not only duplicate rows.
	if _, err := s.db.Exec(`CREATE TEMP TRIGGER reject_duplicate_stage_parent BEFORE INSERT ON stage_sessions
        WHEN EXISTS(SELECT 1 FROM stage_sessions WHERE source_id=NEW.source_id AND id=NEW.id)
        BEGIN SELECT RAISE(FAIL,'duplicate stage parent attempt'); END`); err != nil {
		t.Fatal(err)
	}
	next := batch(id)
	next.Source.Type = "sqlite"
	next.Source.Generation = base.Generation + 1
	next.Source.Offset = 0
	next.Source.SourceSize = 42
	next.Source.Status = "partial"
	next.Outcome.Status = "partial"
	next.Sessions = nil
	next.Turns = nil
	next.Usage = nil
	next.Observations = []Observation{
		{ID: strings.Repeat("a", 64), SessionID: strings.Repeat("9", 64), Kind: "message", Role: "user", TimestampMS: 123},
		{ID: strings.Repeat("b", 64), SessionID: strings.Repeat("9", 64), Kind: "message", Role: "assistant", TimestampMS: 124},
	}
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next}); err != nil {
		t.Fatalf("duplicate parent insert on one Hermes page: %v", err)
	}
	var got int
	if err := s.db.QueryRow(`SELECT count(*) FROM stage_observations WHERE source_id=?`, id).Scan(&got); err != nil || got != 2 {
		t.Fatalf("observations = %d, %v", got, err)
	}
}
