//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUndatedStagedUsageSurvivesPromotion(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Usage[0].ID = strings.Repeat("2", 64)
	next.Usage[0].TimestampMS = 0
	next.Usage[0].Semantics = "cumulative"
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, ok, err := s.Stage(ctx, id)
	if err != nil || !ok {
		t.Fatalf("stage: %v %v", ok, err)
	}
	var stamp sql.NullInt64
	var output int64
	if err := s.db.QueryRow(`SELECT timestamp_ms,output_tokens FROM stage_usage WHERE id=?`, next.Usage[0].ID).Scan(&stamp, &output); err != nil || stamp.Valid || output != 5 {
		t.Fatalf("undated stage: %+v %d %v", stamp, output, err)
	}
	bad := next
	bad.Usage = append([]UsageEvent(nil), next.Usage...)
	bad.Usage[0].TimestampMS = -1
	bad.Source.Offset++
	bad.Source.SourceSize++
	if err := s.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: bad}); err == nil {
		t.Fatal("negative staged usage accepted")
	}
	if err := s.PromoteStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT timestamp_ms,output_tokens FROM usage_events WHERE id=?`, next.Usage[0].ID).Scan(&stamp, &output); err != nil || stamp.Valid || output != 5 {
		t.Fatalf("undated promoted usage: %+v %d %v", stamp, output, err)
	}
}

func TestStageRevisionSurvivesDiscardAndIdenticalRestart(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Source.Offset = 4
	next.Source.Status = "partial"
	next.Source.SourceSize = 80
	next.Outcome.Status = "partial"
	start := StageBatch{Base: base, Batch: next}
	if err := s.RestartStage(ctx, start); err != nil {
		t.Fatal(err)
	}
	stale, _, _ := s.Stage(ctx, id)
	if err := s.RestartStage(ctx, StageBatch{Expected: &stale, Batch: next}); err != nil {
		t.Fatal(err)
	}
	current, _, _ := s.Stage(ctx, id)
	if current.Revision <= stale.Revision {
		t.Fatal("restart reused revision")
	}
	if observations, usage, err := s.StageCounts(ctx, stale); !errors.Is(err, ErrConflict) || observations != 0 || usage != 0 {
		t.Fatalf("stale count handle: %d %d %v", observations, usage, err)
	}
	if observations, usage, err := s.StageCounts(ctx, current); err != nil || observations != 1 || usage != 1 {
		t.Fatalf("current stage counts: %d %d %v", observations, usage, err)
	}
	if err := s.AdvanceStage(ctx, StageBatch{Expected: &stale, Batch: next}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale restart handle: %v", err)
	}
	if err := s.DiscardStage(ctx, current); err != nil {
		t.Fatal(err)
	}
	if err := s.RestartStage(ctx, start); err != nil {
		t.Fatal(err)
	}
	newStage, _, _ := s.Stage(ctx, id)
	if newStage.Revision <= current.Revision {
		t.Fatal("discard reused revision")
	}
	if err := s.DiscardStage(ctx, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale discard handle: %v", err)
	}
}

func TestStageCursorSizeAndEOFProtectPublishedHistory(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	old := batch(id)
	if err := s.Apply(ctx, old); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	replacement := batch(id)
	replacement.Source.Generation++
	replacement.Source.Offset = 80
	replacement.Source.SourceSize = 100
	replacement.Observations[0].ID = strings.Repeat("1", 64)
	replacement.Usage[0].ID = strings.Repeat("2", 64)
	checkOld := func() {
		t.Helper()
		if got, _, err := s.Cursor(ctx, id); err != nil || got != base {
			t.Fatalf("published cursor changed: %+v %v", got, err)
		}
		if got := counts(t, s); got[3] != 1 || got[4] != 1 {
			t.Fatalf("published evidence changed: %v", got)
		}
		var n int
		if err := s.db.QueryRow(`SELECT count(*) FROM observations WHERE id=?`, old.Observations[0].ID).Scan(&n); err != nil || n != 1 {
			t.Fatalf("old observation lost: %d %v", n, err)
		}
	}
	for _, size := range []int64{0, 79, 100} {
		bad := replacement
		bad.Source.SourceSize = size
		if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: bad, EOF: true}); err == nil {
			t.Fatalf("accepted EOF offset 80 with source size %d", size)
		}
		if _, ok, err := s.Stage(ctx, id); err != nil || ok {
			t.Fatalf("invalid restart left stage: %v %v", ok, err)
		}
		checkOld()
	}
	partial := replacement
	partial.Source.Offset = 20
	partial.Source.SourceSize = 19
	partial.Source.Status = "partial"
	partial.Outcome.Status = "partial"
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: partial}); err == nil {
		t.Fatal("accepted partial offset beyond source size")
	}
	if _, ok, err := s.Stage(ctx, id); err != nil || ok {
		t.Fatalf("invalid partial restart left stage: %v %v", ok, err)
	}
	checkOld()
	partial.Source.SourceSize = 100
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: partial}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	beyond := partial
	beyond.Source.Offset = 30
	beyond.Source.SourceSize = 29
	if err := s.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: beyond}); err == nil {
		t.Fatal("accepted partial advance beyond source size")
	}
	if got, ok, err := s.Stage(ctx, id); err != nil || !ok || got != stage {
		t.Fatalf("invalid partial advance changed stage: %+v %v", got, err)
	}
	checkOld()
	for _, size := range []int64{0, 79, 100} {
		bad := replacement
		bad.Source.SourceSize = size
		if err := s.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: bad, EOF: true}); err == nil {
			t.Fatalf("accepted advance EOF offset 80 with source size %d", size)
		}
		if got, ok, err := s.Stage(ctx, id); err != nil || !ok || got != stage {
			t.Fatalf("invalid advance changed stage: %+v %v", got, err)
		}
		checkOld()
	}
	if _, err := s.db.Exec(`UPDATE replacement_stages SET offset=80,status='complete',outcome_status='complete',eof=1 WHERE source_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Stage(ctx, id); err == nil || ok {
		t.Fatalf("corrupt stored EOF cursor accepted: %v %v", ok, err)
	}
	corrupt := stage
	corrupt.Cursor.Offset = 80
	corrupt.Cursor.Status = "complete"
	corrupt.Outcome.Status = "complete"
	corrupt.EOF = true
	if err := s.PromoteStage(ctx, corrupt); err == nil {
		t.Fatal("corrupt EOF promoted")
	}
	checkOld()
	for _, query := range []string{
		`UPDATE replacement_stages SET offset=80,status='complete',outcome_status='complete',source_size=79,eof=1 WHERE source_id=?`,
		`UPDATE replacement_stages SET base_source_size=41 WHERE source_id=?`,
	} {
		if _, err := s.db.Exec(query, id); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.Stage(ctx, id); err == nil || ok {
			t.Fatalf("corrupt stored size accepted: %v %v", ok, err)
		}
		checkOld()
	}
	if _, err := s.db.Exec(`UPDATE replacement_stages SET base_source_size=42,source_size=100,offset=20,status='partial',outcome_status='partial',eof=0 WHERE source_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := s.DiscardStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	badBase := base
	badBase.SourceSize = 41
	if err := s.RestartStage(ctx, StageBatch{Base: badBase, Batch: replacement}); err == nil {
		t.Fatal("accepted base beyond source size")
	}
	if _, ok, err := s.Stage(ctx, id); err != nil || ok {
		t.Fatalf("invalid base left stage: %v %v", ok, err)
	}
	checkOld()
	replacement.Source.SourceSize = 80
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: replacement, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ = s.Stage(ctx, id)
	if err := s.PromoteStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.Cursor(ctx, id); err != nil || got != replacement.Source.CursorState {
		t.Fatalf("valid EOF not published: %+v %v", got, err)
	}
}

func TestStagedReplacementAcrossRestart(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	oldBatch := batch(id)
	if err := s.Apply(ctx, oldBatch); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Source.Offset = 12
	next.Source.Status = "partial"
	next.Source.SourceSize = 80
	next.Outcome.Status = "partial"
	next.Observations[0].ID = strings.Repeat("1", 64)
	next.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next}); err != nil {
		t.Fatal(err)
	}
	stage, ok, err := s.Stage(ctx, id)
	if err != nil || !ok || stage.Revision != 1 || stage.Base != base || stage.Cursor.Offset != 12 {
		t.Fatalf("stage: %+v %v %v", stage, ok, err)
	}
	sum, err := s.Summary(ctx)
	if err != nil || !sum.Partial || sum.Complete || sum.Observations != 1 || sum.UsageEvents != 1 {
		t.Fatalf("published summary: %+v %v", sum, err)
	}
	if err := s.PromoteStage(ctx, stage); err == nil {
		t.Fatal("partial stage promoted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenExistingWritable(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	stage, ok, err = s2.Stage(ctx, id)
	if err != nil || !ok || stage.Revision != 1 {
		t.Fatalf("reopen: %+v %v", stage, err)
	}
	final := Batch{Source: next.Source, Outcome: ScanOutcome{Status: "complete"}, Observations: []Observation{{ID: strings.Repeat("3", 64), SessionID: oldBatch.Sessions[0].ID, TurnID: oldBatch.Turns[0].ID, Kind: "tool_result", TimestampMS: 140}}}
	final.Source.Offset = 80
	final.Source.Status = "complete"
	if err := s2.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: final, EOF: true}); err != nil {
		t.Fatal(err)
	}
	if err := s2.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: final, EOF: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	if got, _, _ := s2.Cursor(ctx, id); got != base {
		t.Fatalf("published cursor changed: %+v", got)
	}
	stage, _, _ = s2.Stage(ctx, id)
	if err := s2.PromoteStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s2.Stage(ctx, id); err != nil || ok {
		t.Fatalf("stage retained: %v %v", ok, err)
	}
	got, _, _ := s2.Cursor(ctx, id)
	if got.Generation != 2 || got.Offset != 80 {
		t.Fatalf("cursor: %+v", got)
	}
	var old int
	if err := s2.db.QueryRow(`SELECT count(*) FROM observations WHERE id=?`, oldBatch.Observations[0].ID).Scan(&old); err != nil || old != 0 {
		t.Fatalf("old observation remained: %d %v", old, err)
	}
	sum, err = s2.Summary(ctx)
	if err != nil || sum.Partial || sum.Observations != 2 || sum.UsageEvents != 1 {
		t.Fatalf("promoted summary: %+v %v", sum, err)
	}
}

func TestStageCASInvalidationRollbackAndPrivacy(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	b := batch(id)
	b.Source.Generation++
	b.Source.Offset = 4
	b.Source.Status = "partial"
	b.Source.SourceSize = 80
	b.Outcome.Status = "partial"
	b.Observations[0].ID = strings.Repeat("1", 64)
	b.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: b}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: b}); !errors.Is(err, ErrConflict) {
		t.Fatalf("unguarded restart: %v", err)
	}
	bad := b
	bad.Source.Offset = 3
	if err := s.AdvanceStage(ctx, StageBatch{Expected: &stage, Batch: bad}); !errors.Is(err, ErrConflict) {
		t.Fatalf("cursor rewind: %v", err)
	}
	if err := s.Apply(ctx, Batch{Source: Source{ID: id, Harness: "hermes", Type: "jsonl", CursorState: CursorState{Generation: 1, Offset: 43, Fingerprint: base.Fingerprint, Status: "complete"}}, Expected: &base, Outcome: ScanOutcome{Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PromoteStage(ctx, stage); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base: %v", err)
	}
	if got, ok, err := s.Stage(ctx, id); err != nil || ok {
		t.Fatalf("successful live apply retained stage: %+v %v", got, err)
	}
	if err := s.DiscardStage(ctx, stage); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale stage discarded: %v", err)
	}
	data, err := os.ReadFile(opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"synthetic-session.jsonl", "secret-prompt", filepath.Dir(opts.ConfigDir)} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("raw bytes leaked")
		}
	}
}
