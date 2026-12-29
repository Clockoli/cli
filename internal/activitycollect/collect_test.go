package activitycollect

import (
	"context"
	"database/sql"
	"errors"

	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

func fixture(t *testing.T) (*activitystore.Store, string, ai.LocalActivitySource) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	db := filepath.Join(dir, "activity.sqlite")
	s, e := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Join(dir, "config"), DBPath: db})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	path := filepath.Join(dir, "transcript.jsonl")
	return s, db, ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}
}
func appendLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, e := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	for _, line := range lines {
		if _, e = f.WriteString(line + "\n"); e != nil {
			t.Fatal(e)
		}
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
}

const meta = `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"private-session","cwd":"private-project"}}`
const started = `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"private-turn"}}`
const complete = `{"timestamp":"2026-01-01T00:00:03Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"private-turn"}}`
const usage = `{"timestamp":"2026-01-01T00:00:04Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":13,"cached_input_tokens":3,"output_tokens":5}}}}`

func summary(t *testing.T, s *activitystore.Store) activitystore.Summary {
	t.Helper()
	x, e := s.Summary(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	return x
}
func TestCodexRestartAppendAndLateUsage(t *testing.T) {
	s, db, src := fixture(t)
	appendLines(t, src.Path, meta, started, complete)
	out, e := Collect(context.Background(), s, src)
	if e != nil || out.Status != "complete" {
		t.Fatalf("initial: %+v %v", out, e)
	}
	before := summary(t, s)
	if before.Turns != 1 || before.Observations != 2 {
		t.Fatalf("initial counts %+v", before)
	}
	appendLines(t, src.Path, usage, usage)
	out, e = Collect(context.Background(), s, src)
	if e != nil || out.Status != "complete" {
		t.Fatalf("append: %+v %v", out, e)
	}
	after := summary(t, s)
	if after.Turns != 1 || after.Observations != 4 || after.UsageEvents != 2 {
		t.Fatalf("append counts %+v", after)
	}
	out, e = Collect(context.Background(), s, src)
	if e != nil || summary(t, s).UsageEvents != 2 {
		t.Fatalf("restart: %+v %v", out, e)
	}
	raw, e := os.ReadFile(db)
	if e != nil {
		t.Fatal(e)
	}
	for _, secret := range []string{"private-session", "private-turn", "private-project", src.Path} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("sensitive data persisted")
		}
	}
}
func TestPartialResetPreservesGenerationUntilRepair(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started, complete)
	if _, e := Collect(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	old, _, _ := s.Cursor(context.Background(), id)
	if e := os.WriteFile(src.Path, []byte(meta+"\n"+started+"\n"+`{"broken":`+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	out, _ := Collect(context.Background(), s, src)
	if out.Status != "partial" {
		t.Fatalf("reset partial: %+v", out)
	}
	now, _, _ := s.Cursor(context.Background(), id)
	if now.Generation != old.Generation || now.Offset != old.Offset || summary(t, s).Observations != 2 {
		t.Fatal("reset partial lost history")
	}
	changedStart := strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)
	if e := os.WriteFile(src.Path, []byte(meta+"\n"+changedStart+"\n"+complete+"\n"+usage+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	out, e := Collect(context.Background(), s, src)
	if e != nil || out.Status != "complete" {
		t.Fatalf("repair %+v %v", out, e)
	}
	now, _, _ = s.Cursor(context.Background(), id)
	if now.Generation <= old.Generation || summary(t, s).Observations != 3 {
		t.Fatal("replacement did not atomically reconcile")
	}
}
func TestCASRetry(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started)
	calls := 0
	out, e := collectWithReader(context.Background(), s, src, func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		calls++
		r, e := ai.ReadLocalCodexSource(ctx, source, cursor)
		if calls == 1 {
			_, other := Collect(ctx, s, source)
			if other != nil {
				t.Fatal(other)
			}
		}
		return r, e
	})
	if e != nil || out.Status != "complete" || calls != 2 || summary(t, s).Observations != 1 {
		t.Fatalf("CAS retry %+v %v calls %d", out, e, calls)
	}
}
func TestBudgetPrefixCommitsAndRetryDoesNotDuplicate(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started)
	first, err := collectWithReader(context.Background(), s, src, func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		read, readErr := ai.ReadLocalCodexSource(ctx, source, cursor)
		if readErr != nil {
			return read, readErr
		}
		read.Partial = true
		return read, ai.ErrClockoliJSONLBudget
	})
	if !errors.Is(err, ai.ErrClockoliJSONLBudget) || first.Status != "partial" || first.ErrorCode != "budget" || summary(t, s).Observations != 1 {
		t.Fatalf("budget prefix not committed: %+v %v", first, err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	prior, exists, err := s.Cursor(context.Background(), id)
	if err != nil || !exists || prior.Status != "complete" || prior.Offset != prior.SourceSize || prior.Offset != int64(len(meta)+len(started)+2) {
		t.Fatalf("missing stable prefix cursor: %+v %v", prior, err)
	}
	appendLines(t, src.Path, complete)
	second, err := Collect(context.Background(), s, src)
	if err != nil || second.Status != "complete" || second.Observations != 1 || summary(t, s).Observations != 2 {
		t.Fatalf("retry lost or duplicated observations: %+v %v", second, err)
	}
	third, err := Collect(context.Background(), s, src)
	if err != nil || third.Observations != 0 || summary(t, s).Observations != 2 {
		t.Fatalf("idempotent retry: %+v %v", third, err)
	}
}

func TestBudgetOnResetKeepsOldGenerationUntilComplete(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started, complete)
	if _, err := Collect(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	old, _, _ := s.Cursor(context.Background(), id)
	changed := strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+changed+"\n"+complete+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := collectWithReader(context.Background(), s, src, func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		read, readErr := ai.ReadLocalCodexSource(ctx, source, cursor)
		if readErr != nil {
			return read, readErr
		}
		read.Partial = true
		return read, ai.ErrClockoliJSONLBudget
	})
	now, _, _ := s.Cursor(context.Background(), id)
	if !errors.Is(err, ai.ErrClockoliJSONLBudget) || out.Status != "partial" || out.ErrorCode != "budget" || now.Generation != old.Generation || now.Offset != old.Offset || summary(t, s).Observations != 2 {
		t.Fatalf("partial reset replaced existing generation: %+v %+v %v", out, now, err)
	}
	out, err = Collect(context.Background(), s, src)
	now, _, _ = s.Cursor(context.Background(), id)
	if err != nil || out.Status != "complete" || now.Generation != old.Generation+1 || summary(t, s).Observations != 2 {
		t.Fatalf("complete reset not committed: %+v %+v %v", out, now, err)
	}
}

func TestPromotionReportsAllStagedBatchesAndUsageOnlyOnSuccess(t *testing.T) {
	s, _, src := fixture(t)
	ctx := context.Background()
	appendLines(t, src.Path, meta, started)
	if _, err := Collect(ctx, s, src); err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+changed+"\n"+usage+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := collectWithReader(ctx, s, src, func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		read, err := ai.ReadLocalCodexSource(ctx, source, cursor)
		if err == nil {
			read.Partial = true
			return read, ai.ErrClockoliJSONLBudget
		}
		return read, err
	})
	if !errors.Is(err, ai.ErrClockoliJSONLBudget) || first.Status != "partial" || first.Observations != 0 || first.UsageEvents != 0 || summary(t, s).UsageEvents != 0 {
		t.Fatalf("private first batch: %+v %v", first, err)
	}
	appendLines(t, src.Path, complete, usage)
	second, err := Collect(ctx, s, src)
	if err != nil || second.Status != "complete" || second.Observations != 4 || second.UsageEvents != 2 || summary(t, s).Observations != 4 || summary(t, s).UsageEvents != 2 {
		t.Fatalf("promoted batches: %+v %v", second, err)
	}
	third, err := Collect(ctx, s, src)
	if err != nil || third.Observations != 0 || third.UsageEvents != 0 {
		t.Fatalf("repeat promotion counted: %+v %v", third, err)
	}
}

func TestFailedPromotionDoesNotReportPrivateCounts(t *testing.T) {
	s, _, src := fixture(t)
	ctx := context.Background()
	id, err := s.SourceID("codex", "jsonl", src.Path)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.SourceID("codex", "jsonl", src.Path+"-other")
	if err != nil {
		t.Fatal(err)
	}
	base := activitystore.Source{ID: id, Harness: "codex", Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Fingerprint: s.ScopedID("fingerprint", "old"), Status: "complete"}}
	foreign := base
	foreign.ID = other
	foreignObservation := s.ScopedID("observation", "other")
	session := s.ScopedID("session", "synthetic")
	if err := s.Apply(ctx, activitystore.Batch{Source: base, Outcome: activitystore.ScanOutcome{Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(ctx, activitystore.Batch{Source: foreign, Sessions: []activitystore.Session{{ID: session}}, Observations: []activitystore.Observation{{ID: foreignObservation, SessionID: session, Kind: "message"}}, Outcome: activitystore.ScanOutcome{Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	next := base
	next.Generation++
	next.Fingerprint = s.ScopedID("fingerprint", "new")
	if err := s.RestartStage(ctx, activitystore.StageBatch{Base: base.CursorState, EOF: true, Batch: activitystore.Batch{
		Source: next, Observations: []activitystore.Observation{{ID: foreignObservation, SessionID: session, Kind: "message"}},
		Usage:   []activitystore.UsageEvent{{ID: s.ScopedID("usage", "new"), SessionID: session, Semantics: "delta", ScopeID: session, ScopeKind: "session"}},
		Outcome: activitystore.ScanOutcome{Status: "complete"},
	}}); err != nil {
		t.Fatal(err)
	}
	stage, ok, err := s.Stage(ctx, id)
	if err != nil || !ok {
		t.Fatalf("stage unavailable: %v", err)
	}
	out, err := promoteWithCounts(ctx, s, stage)
	if err == nil || errors.Is(err, activitystore.ErrConflict) || out.Status != "partial" || out.ErrorCode != "io" || out.Observations != 0 || out.UsageEvents != 0 || summary(t, s).Observations != 1 || summary(t, s).UsageEvents != 0 {
		t.Fatalf("failed I/O promotion inflated counts or misclassified: %+v %v", out, err)
	}
}

func TestPromotionCASConflictsAreNotIOOrComplete(t *testing.T) {
	for _, conflictAt := range []string{"counts", "promotion"} {
		t.Run(conflictAt, func(t *testing.T) {
			s, _, src := fixture(t)
			ctx := context.Background()
			id, err := s.SourceID(src.Harness, src.Type, src.Path)
			if err != nil {
				t.Fatal(err)
			}
			session := s.ScopedID("session", "private-session")
			oldObservation := s.ScopedID("observation", "old")
			base := activitystore.Source{ID: id, Harness: src.Harness, Type: src.Type, CursorState: activitystore.CursorState{Generation: 1, Fingerprint: s.ScopedID("fingerprint", "old"), Status: "complete"}}
			if err := s.Apply(ctx, activitystore.Batch{Source: base, Sessions: []activitystore.Session{{ID: session}}, Observations: []activitystore.Observation{{ID: oldObservation, SessionID: session, Kind: "message"}}, Outcome: activitystore.ScanOutcome{Status: "complete"}}); err != nil {
				t.Fatal(err)
			}
			next := base
			next.Generation++
			next.Fingerprint = s.ScopedID("fingerprint", "new")
			if err := s.RestartStage(ctx, activitystore.StageBatch{Base: base.CursorState, EOF: true, Batch: activitystore.Batch{
				Source: next, Sessions: []activitystore.Session{{ID: session}},
				Observations: []activitystore.Observation{{ID: s.ScopedID("observation", "new"), SessionID: session, Kind: "message"}},
				Usage:        []activitystore.UsageEvent{{ID: s.ScopedID("usage", "new"), SessionID: session, Semantics: "delta", ScopeID: session, ScopeKind: "session"}},
				Outcome:      activitystore.ScanOutcome{Status: "complete"},
			}}); err != nil {
				t.Fatal(err)
			}
			stage, ok, err := s.Stage(ctx, id)
			if err != nil || !ok {
				t.Fatalf("stage: %v %v", ok, err)
			}
			var out Outcome
			if conflictAt == "counts" {
				// A concurrent stage revision invalidates the counted handle.
				stage.Revision--
				out, err = promoteWithCounts(ctx, s, stage)
			} else {
				// Simulate another writer changing the published base after counts.
				out, err = promoteWithCountsWithHook(ctx, s, stage, func() {
					changed := base
					changed.Status = "partial"
					if applyErr := s.Apply(ctx, activitystore.Batch{Source: changed, Expected: &base.CursorState, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "unknown"}}); applyErr != nil {
						t.Fatal(applyErr)
					}
				})
			}
			if !errors.Is(err, activitystore.ErrConflict) || out.Status != "partial" || out.ErrorCode != "unknown" || out.Observations != 0 || out.UsageEvents != 0 {
				t.Fatalf("CAS conflict reported as success or I/O: %+v %v", out, err)
			}
			published, exists, readErr := s.Cursor(ctx, id)
			if readErr != nil || !exists || published.Generation != base.Generation || published.Fingerprint != base.Fingerprint || summary(t, s).Observations != 1 || summary(t, s).UsageEvents != 0 {
				t.Fatalf("conflict published private evidence: %+v %v", published, readErr)
			}
		})
	}
}

func TestStagedPrefixRewriteRestartsWithoutPublishingStaleRows(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started, complete)
	if _, err := Collect(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	base, _, _ := s.Cursor(context.Background(), id)
	changed := strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+changed+"\n"+`{"unfinished":`), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := Collect(context.Background(), s, src)
	stage, ok, stageErr := s.Stage(context.Background(), id)
	if err != nil || first.Status != "partial" || !ok || stageErr != nil || stage.EOF || stage.Cursor.Offset == 0 || summary(t, s).Observations != 2 {
		t.Fatalf("first stage %+v %v %+v %v", first, err, stage, stageErr)
	}
	// Same-length rewrite of the accepted prefix must restart, not append to it.
	rewritten := strings.Replace(changed, "00:00:02Z", "00:00:04Z", 1)
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+rewritten+"\n"+usage+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := Collect(context.Background(), s, src)
	current, _, _ := s.Cursor(context.Background(), id)
	if err != nil || second.Status != "complete" || current.Generation != base.Generation+1 || summary(t, s).Observations != 2 || summary(t, s).UsageEvents != 1 {
		t.Fatalf("rewrite %+v %v cursor %+v", second, err, current)
	}
	if _, ok, err := s.Stage(context.Background(), id); err != nil || ok {
		t.Fatal("stage was not cleared")
	}
}

func TestStageFinalReadRevalidatesActualEOF(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started)
	if _, err := Collect(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)+"\n"+`{"tail":`), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := Collect(context.Background(), s, src); err != nil || out.Status != "partial" {
		t.Fatalf("stage: %+v %v", out, err)
	}
	// The final read sees the last line, but a complete line is appended
	// immediately before the independent EOF check.
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)+"\n"+complete+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	reader := func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		calls++
		read, err := ai.ReadLocalCodexSource(ctx, source, cursor)
		if calls == 1 && err == nil {
			appendLines(t, source.Path, usage)
		}
		return read, err
	}
	out, err := collectWithReader(context.Background(), s, src, reader)
	stage, ok, stageErr := s.Stage(context.Background(), id)
	if err == nil || out.Status != "partial" || !ok || stageErr != nil || stage.EOF || stage.Cursor.Status == "complete" || summary(t, s).Observations != 1 {
		t.Fatalf("false EOF: %+v %v %+v %v", out, err, stage, stageErr)
	}
	out, err = Collect(context.Background(), s, src)
	if err != nil || out.Status != "complete" || summary(t, s).Observations != 3 {
		t.Fatalf("retry: %+v %v", out, err)
	}
}

func TestStageFinalReadRejectsNewIncompleteTail(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started)
	if _, err := Collect(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	changed := strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+changed+"\n"+`{"tail":`), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := Collect(context.Background(), s, src); err != nil || out.Status != "partial" {
		t.Fatalf("stage %+v %v", out, err)
	}
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+changed+"\n"+complete+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	out, err := collectWithReader(context.Background(), s, src, func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		calls++
		read, readErr := ai.ReadLocalCodexSource(ctx, source, cursor)
		if calls == 1 && readErr == nil {
			f, e := os.OpenFile(source.Path, os.O_APPEND|os.O_WRONLY, 0600)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = f.WriteString(`{"unfinished":`); e != nil {
				t.Fatal(e)
			}
			if e = f.Close(); e != nil {
				t.Fatal(e)
			}
		}
		return read, readErr
	})
	stage, ok, e := s.Stage(context.Background(), id)
	if err == nil || out.Status != "partial" || !ok || e != nil || stage.EOF || summary(t, s).Observations != 1 {
		t.Fatalf("incomplete tail published: %+v %v", out, err)
	}
}

func TestStageReadFailureRetainsStageAndCASReload(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started)
	if _, err := Collect(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)+"\n"+`{"incomplete":`), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := Collect(context.Background(), s, src); err != nil || out.Status != "partial" {
		t.Fatalf("stage: %+v %v", out, err)
	}
	stage, _, _ := s.Stage(context.Background(), id)
	failed, err := collectWithReader(context.Background(), s, src, func(context.Context, ai.LocalActivitySource, ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		return ai.LocalActivityRead{}, errors.New("synthetic read failure")
	})
	preserved, ok, _ := s.Stage(context.Background(), id)
	if err == nil || failed.Status != "partial" || !ok || preserved != stage || summary(t, s).Observations != 1 {
		t.Fatalf("failed read changed stage: %+v %v", failed, err)
	}
	// A concurrent successful Apply invalidates the stage while our reader
	// holds its old revision. Retry must reload and never promote that handle.
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)+"\n"+complete+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	out, err := collectWithReader(context.Background(), s, src, func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		calls++
		read, readErr := ai.ReadLocalCodexSource(ctx, source, cursor)
		if calls == 1 {
			live, _, e := s.Cursor(ctx, id)
			if e != nil {
				t.Fatal(e)
			}
			changed := live
			changed.Status = "partial"
			if e = s.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: src.Harness, Type: src.Type, CursorState: changed}, Expected: &live, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "unknown"}}); e != nil {
				t.Fatal(e)
			}
		}
		return read, readErr
	})
	if err != nil || out.Status != "complete" || calls < 2 || summary(t, s).Observations != 2 {
		t.Fatalf("CAS reload %+v %v calls %d", out, err, calls)
	}
}

func TestMissingSourceInvalidatesStageWithoutDeletingHistory(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started)
	if _, err := Collect(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)+"\n"+`{"tail":`), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := Collect(context.Background(), s, src); err != nil || out.Status != "partial" {
		t.Fatalf("stage %+v %v", out, err)
	}
	if _, ok, _ := s.Stage(context.Background(), id); !ok {
		t.Fatal("missing stage")
	}
	if err := os.Remove(src.Path); err != nil {
		t.Fatal(err)
	}
	if reconciled, err := ReconcileMissing(context.Background(), s, src.Harness, nil); err != nil || reconciled.Missing != 1 {
		t.Fatalf("missing %+v %v", reconciled, err)
	}
	if _, ok, err := s.Stage(context.Background(), id); err != nil || ok {
		t.Fatal("missing source retained stage")
	}
	got := summary(t, s)
	if got.Observations != 1 || !got.Partial || got.Outcomes[0].Status != "missing" {
		t.Fatalf("history %+v", got)
	}
}

func TestAlreadyMissingSourceDiscardsReappearedPrivateStage(t *testing.T) {
	s, _, src := fixture(t)
	ctx := context.Background()
	appendLines(t, src.Path, meta, started, usage)
	if _, err := Collect(ctx, s, src); err != nil {
		t.Fatal(err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	if err := os.Remove(src.Path); err != nil {
		t.Fatal(err)
	}
	if out, err := ReconcileMissing(ctx, s, src.Harness, nil); err != nil || out.Missing != 1 {
		t.Fatalf("initial missing: %+v %v", out, err)
	}
	old, _, _ := s.Cursor(ctx, id)
	before := summary(t, s)
	changed := strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)
	appendLines(t, src.Path, meta, changed, usage, complete)
	out, err := collectWithReader(ctx, s, src, func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		read, readErr := ai.ReadLocalCodexSource(ctx, source, cursor)
		if readErr != nil {
			return read, readErr
		}
		read.Partial = true
		return read, ai.ErrClockoliJSONLBudget
	})
	if !errors.Is(err, ai.ErrClockoliJSONLBudget) || out.Status != "partial" {
		t.Fatalf("private replacement: %+v %v", out, err)
	}
	if stage, ok, err := s.Stage(ctx, id); err != nil || !ok || stage.Base != old || stage.Cursor.Offset <= old.Offset {
		t.Fatalf("expected new private prefix: %+v %v", stage, err)
	}
	if err := os.Remove(src.Path); err != nil {
		t.Fatal(err)
	}
	result, err := ReconcileMissing(ctx, s, src.Harness, nil)
	if err != nil || result.Missing != 0 {
		t.Fatalf("already missing: %+v %v", result, err)
	}
	if _, ok, err := s.Stage(ctx, id); err != nil || ok {
		t.Fatalf("private stage survived: %v %v", ok, err)
	}
	current, _, err := s.Cursor(ctx, id)
	after := summary(t, s)
	if err != nil || current != old || after.Observations != before.Observations || after.UsageEvents != before.UsageEvents || !after.Partial || len(after.Outcomes) != 1 || after.Outcomes[0].Status != "missing" {
		t.Fatalf("published history changed: %+v %+v %v", current, after, err)
	}
}

func TestAlreadyMissingStageDiscardRetriesRevisionConflict(t *testing.T) {
	for _, exhaust := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry", true: "exhaust"}[exhaust], func(t *testing.T) {
			s, _, src := fixture(t)
			ctx := context.Background()
			appendLines(t, src.Path, meta, started)
			if _, err := Collect(ctx, s, src); err != nil {
				t.Fatal(err)
			}
			id, _ := s.SourceID(src.Harness, src.Type, src.Path)
			if out, err := ReconcileMissing(ctx, s, src.Harness, nil); err != nil || out.Missing != 1 {
				t.Fatalf("mark missing: %+v %v", out, err)
			}
			base, _, _ := s.Cursor(ctx, id)
			changed := strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)
			if err := os.WriteFile(src.Path, []byte(meta+"\n"+changed+"\n"+`{"tail":`), 0600); err != nil {
				t.Fatal(err)
			}
			if out, err := Collect(ctx, s, src); err != nil || out.Status != "partial" {
				t.Fatalf("stage: %+v %v", out, err)
			}
			oldStage, ok, err := s.Stage(ctx, id)
			if err != nil || !ok {
				t.Fatalf("stage unavailable: %v", err)
			}
			calls := 0
			result, err := reconcileMissingWithHook(ctx, s, src.Harness, nil, func() {
				calls++
				if calls > 1 && !exhaust {
					return
				}
				stage, ok, e := s.Stage(ctx, id)
				if e != nil || !ok {
					t.Fatalf("stage missing during race: %v", e)
				}
				write := activitystore.StageBatch{Base: base, Expected: &stage, Batch: activitystore.Batch{
					Source:  activitystore.Source{ID: id, Harness: src.Harness, Type: src.Type, CursorState: stage.Cursor},
					Outcome: stage.Outcome,
				}}
				if e := s.AdvanceStage(ctx, write); e != nil {
					t.Fatalf("concurrent revision: %v", e)
				}
			})
			if exhaust {
				if !errors.Is(err, activitystore.ErrConflict) || result.Missing != 0 || calls != 5 {
					t.Fatalf("conflict exhaustion: %+v %v calls %d", result, err, calls)
				}
				stage, ok, e := s.Stage(ctx, id)
				if e != nil || !ok || stage.Revision <= oldStage.Revision {
					t.Fatalf("concurrent stage lost: %+v %v", stage, e)
				}
			} else {
				if err != nil || result.Missing != 0 || calls != 2 {
					t.Fatalf("retry: %+v %v calls %d", result, err, calls)
				}
				if _, ok, e := s.Stage(ctx, id); e != nil || ok {
					t.Fatalf("stage survived retry: %v %v", ok, e)
				}
			}
			current, _, e := s.Cursor(ctx, id)
			if e != nil || current != base || summary(t, s).Observations != 1 {
				t.Fatalf("published history changed: %+v %v", current, e)
			}
		})
	}
}

func TestStablePartialCommitsPrefixWithoutSkippingGap(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started, `{"malformed":`, complete)
	out, err := Collect(context.Background(), s, src)
	if err == nil || out.Status != "partial" || out.ErrorCode != "parse" {
		t.Fatalf("expected parse partial: %+v %v", out, err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	cursor, exists, err := s.Cursor(context.Background(), id)
	if err != nil || !exists || cursor.Offset != int64(len(meta)+1+len(started)+1) || summary(t, s).Observations != 1 {
		t.Fatal("accepted prefix not committed or malformed line skipped")
	}
	out, err = Collect(context.Background(), s, src)
	if err == nil || out.Status != "partial" || summary(t, s).Observations != 1 {
		t.Fatalf("retry crossed gap: %+v %v", out, err)
	}
}

func TestUnavailableDoesNotAdvance(t *testing.T) {
	s, _, src := fixture(t)
	out, e := Collect(context.Background(), s, src)
	if e == nil || out.Status != "unavailable" || summary(t, s).Sources != 0 {
		t.Fatalf("missing %+v %v", out, e)
	}
}

func TestVanishedAfterDiscoveryKeepsReplayableCursorAndHistory(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started, usage)
	if _, err := Collect(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	old, _, _ := s.Cursor(context.Background(), id)
	before := summary(t, s)
	if err := os.Remove(src.Path); err != nil {
		t.Fatal(err)
	}
	out, err := Collect(context.Background(), s, src)
	if err == nil || out.Status != "partial" || out.ErrorCode != "io" {
		t.Fatalf("vanished: %+v %v", out, err)
	}
	now, _, _ := s.Cursor(context.Background(), id)
	after := summary(t, s)
	if now.Generation != old.Generation || now.Offset != old.Offset || now.Fingerprint != old.Fingerprint || now.SourceIdentity != old.SourceIdentity || now.Status != "partial" || after.Complete || !after.Partial || after.Observations != before.Observations || after.UsageEvents != before.UsageEvents || after.Outcomes[0].Status != "partial" {
		t.Fatalf("history/status: %+v %+v", now, after)
	}
	appendLines(t, src.Path, meta, started, usage)
	if out, err := Collect(context.Background(), s, src); err != nil || out.Status != "complete" {
		t.Fatalf("repair: %+v %v", out, err)
	}
}

func TestReconcileMissingEmptyAndReappearance(t *testing.T) {
	s, _, src := fixture(t)
	appendLines(t, src.Path, meta, started, usage)
	if _, err := Collect(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	old, _, _ := s.Cursor(context.Background(), id)
	before := summary(t, s)
	// Discovery can omit a file transiently while the underlying identity stays
	// intact; reappearance must resume at the old cursor rather than replay it.
	result, err := ReconcileMissing(context.Background(), s, "codex", []ai.LocalActivitySource{})
	if err != nil || result.Missing != 1 {
		t.Fatalf("reconcile: %+v %v", result, err)
	}
	now, _, _ := s.Cursor(context.Background(), id)
	after := summary(t, s)
	if now.Generation != old.Generation || now.Offset != old.Offset || now.Fingerprint != old.Fingerprint || now.Status != "missing" || after.Observations != before.Observations || after.UsageEvents != before.UsageEvents || !after.Partial || after.Outcomes[0].Status != "missing" {
		t.Fatalf("lost history: %+v %+v", now, after)
	}
	result, err = ReconcileMissing(context.Background(), s, "codex", nil)
	if err != nil || result.Missing != 0 {
		t.Fatalf("idempotence: %+v %v", result, err)
	}
	appendLines(t, src.Path, usage)
	out, err := Collect(context.Background(), s, src)
	current, _, _ := s.Cursor(context.Background(), id)
	if err != nil || out.Status != "complete" || current.Generation != old.Generation || current.Offset <= old.Offset || summary(t, s).Observations != before.Observations+1 || summary(t, s).UsageEvents != before.UsageEvents+1 {
		t.Fatalf("reappearance: %+v %v cursor %+v", out, err, current)
	}
}

func TestReconcileMissingSubsetAndCASRetry(t *testing.T) {
	s, _, src := fixture(t)
	other := src
	other.Path = filepath.Join(filepath.Dir(src.Path), "other.jsonl")
	for _, source := range []ai.LocalActivitySource{src, other} {
		appendLines(t, source.Path, meta, started)
		if _, err := Collect(context.Background(), s, source); err != nil {
			t.Fatal(err)
		}
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	calls := 0
	result, err := reconcileMissingWithHook(context.Background(), s, "codex", []ai.LocalActivitySource{other}, func() {
		calls++
		if calls != 1 {
			return
		}
		previous, exists, e := s.Cursor(context.Background(), id)
		if e != nil || !exists {
			t.Fatal(e)
		}
		changed := previous
		changed.Status = "partial"
		if e := s.Apply(context.Background(), activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "codex", Type: "jsonl", CursorState: changed}, Expected: &previous, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "io"}}); e != nil {
			t.Fatal(e)
		}
	})
	if err != nil || result.Missing != 1 || calls < 2 {
		t.Fatalf("retry: %+v %v calls %d", result, err, calls)
	}
	rows, err := s.StoredSources(context.Background(), "codex")
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	statuses := map[string]string{}
	for _, row := range rows {
		statuses[row.ID] = row.Cursor.Status
	}
	otherID, _ := s.SourceID(other.Harness, other.Type, other.Path)
	if statuses[id] != "missing" || statuses[otherID] != "complete" || summary(t, s).Observations != 2 {
		t.Fatalf("subset: %+v", statuses)
	}
	if _, err := ReconcileMissing(context.Background(), s, "invalid", nil); err == nil {
		t.Fatal("invalid harness accepted")
	}
	if _, err := ReconcileMissing(context.Background(), s, "codex", []ai.LocalActivitySource{{Harness: "claude", Type: "jsonl", Path: src.Path}}); err == nil {
		t.Fatal("mismatched discovery accepted")
	}
}
func TestNullableCounters(t *testing.T) {
	s, db, src := fixture(t)
	appendLines(t, src.Path, meta, `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":4}}}}`)
	if _, e := Collect(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	conn, e := sql.Open("sqlite", db)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	var output sql.NullInt64
	if e = conn.QueryRow("SELECT output_tokens FROM usage_events").Scan(&output); e != nil || output.Valid {
		t.Fatalf("unknown output became known: %v %+v", e, output)
	}
}

func TestTwoSourcesShareTurnWithoutOverwritingTerminal(t *testing.T) {
	s, db, source := fixture(t)
	appendLines(t, source.Path, meta, started, complete)
	if _, err := Collect(context.Background(), s, source); err != nil {
		t.Fatal(err)
	}
	other := source
	other.Path = filepath.Join(filepath.Dir(source.Path), "fork.jsonl")
	appendLines(t, other.Path, meta, usage)
	if _, err := Collect(context.Background(), s, other); err != nil {
		t.Fatal(err)
	}
	counts := summary(t, s)
	if counts.Sources != 2 || counts.Sessions != 1 || counts.Turns != 1 || counts.UsageEvents != 1 {
		t.Fatalf("shared metadata: %+v", counts)
	}
	dbConn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer dbConn.Close()
	var status string
	var start, end sql.NullInt64
	if err := dbConn.QueryRow("SELECT status,started_ms,ended_ms FROM turns").Scan(&status, &start, &end); err != nil {
		t.Fatal(err)
	}
	if status != "completed" || !start.Valid || !end.Valid {
		t.Fatalf("lost terminal evidence: %s %+v %+v", status, start, end)
	}
	appendLines(t, other.Path, started, `{"timestamp":"2026-01-01T00:00:05Z","type":"event_msg","payload":{"type":"turn_aborted","turn_id":"private-turn"}}`)
	if _, err := Collect(context.Background(), s, other); err != nil {
		t.Fatal(err)
	}
	if err := dbConn.QueryRow("SELECT status FROM turns").Scan(&status); err != nil || status != "conflicting" {
		t.Fatalf("contradictory terminal: %s %v", status, err)
	}
}

func TestClaudeMessageSnapshotsAndSessionScope(t *testing.T) {
	s, db, source := fixture(t)
	source.Harness = "claude"
	appendLines(t, source.Path,
		`{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","sessionId":"private-session","usage":{"input_tokens":8},"message":{"id":"private-message","role":"assistant","usage":{"input_tokens":2}}}`,
		`{"type":"assistant","timestamp":"2026-01-01T00:00:02Z","sessionId":"private-session","message":{"id":"private-message","role":"assistant","usage":{"input_tokens":4}}}`)
	if _, err := Collect(context.Background(), s, source); err != nil {
		t.Fatal(err)
	}
	counts := summary(t, s)
	if counts.UsageEvents != 2 || counts.Observations != 3 {
		t.Fatalf("snapshot counts: %+v", counts)
	}
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var input int64
	if err := conn.QueryRow("SELECT input_tokens FROM usage_events WHERE scope_kind='message'").Scan(&input); err != nil || input != 4 {
		t.Fatalf("latest snapshot: %d %v", input, err)
	}
	appendLines(t, source.Path, `{"type":"assistant","timestamp":"2026-01-01T00:00:03Z","sessionId":"private-session","message":{"id":"private-message","role":"assistant","usage":{"input_tokens":6}}}`)
	if _, err := Collect(context.Background(), s, source); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow("SELECT input_tokens FROM usage_events WHERE scope_kind='message'").Scan(&input); err != nil || input != 6 || summary(t, s).UsageEvents != 2 {
		t.Fatalf("append snapshot: %d %v", input, err)
	}
}

func TestMultiFileEndReplacementSurvivesRestart(t *testing.T) {
	s, db, endSource := fixture(t)
	startSource := endSource
	startSource.Path = filepath.Join(filepath.Dir(endSource.Path), "start.jsonl")
	appendLines(t, endSource.Path, meta, complete)
	appendLines(t, startSource.Path, meta, started)
	for _, src := range []ai.LocalActivitySource{endSource, startSource} {
		if _, err := Collect(context.Background(), s, src); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	check := func(want string, hasEnd bool) {
		t.Helper()
		var status string
		var start, end sql.NullInt64
		if err := conn.QueryRow(`SELECT status,started_ms,ended_ms FROM turns`).Scan(&status, &start, &end); err != nil || status != want || !start.Valid || end.Valid != hasEnd {
			t.Fatalf("lifecycle %q %v %v: %v", status, start, end, err)
		}
	}
	check("completed", true)
	if err := os.WriteFile(endSource.Path, []byte(meta+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(context.Background(), s, endSource); err != nil {
		t.Fatal(err)
	}
	check("active", false)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Join(filepath.Dir(db), "config"), DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := Collect(context.Background(), reopened, startSource); err != nil {
		t.Fatal(err)
	}
	check("active", false)
}

func TestCompleteCodexProjectionOwnsOnlyEnclosedEvents(t *testing.T) {
	s, db, src := fixture(t)
	const instruction = `{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"user_message","message":"test"}}`
	appendLines(t, src.Path, meta, started, instruction, strings.Replace(usage, "00:00:04", "00:00:02", 1), complete, usage)
	if _, e := Collect(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	d, e := sql.Open("sqlite", db)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	var users, owned int
	if e = d.QueryRow("SELECT (SELECT count(*) FROM observations WHERE role='user' AND turn_id IS NOT NULL),count(*) FROM usage_events WHERE turn_id IS NOT NULL").Scan(&users, &owned); e != nil || users != 1 || owned != 1 {
		t.Fatal("native turn lost or late counter assigned", e, users, owned)
	}
}

func TestClaudeMessageUsesExactNativeParent(t *testing.T) {
	s, path, src := fixture(t)
	src.Harness = "claude"
	appendLines(t, src.Path,
		`{"type":"user","uuid":"user-1","timestamp":"2026-01-01T00:00:01Z","sessionId":"s","message":{"role":"user","content":"test"}}`,
		`{"type":"assistant","parentUuid":"user-1","timestamp":"2026-01-01T00:00:02Z","sessionId":"s","message":{"id":"reply-1","role":"assistant","usage":{"input_tokens":7}}}`,
		`{"type":"assistant","parentUuid":"other","timestamp":"2026-01-01T00:00:03Z","sessionId":"s","message":{"id":"reply-2","role":"assistant","usage":{"input_tokens":11}}}`)
	if _, e := Collect(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	assertMessageOwner(t, path)
}
func assertMessageOwner(t *testing.T, path string) {
	d, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	var n, input int
	if e = d.QueryRow("SELECT count(*),sum(input_tokens) FROM observations o JOIN usage_events u USING(source_id,session_id,turn_id) WHERE o.role='user'").Scan(&n, &input); e != nil || n != 1 || input != 7 {
		t.Fatalf("message owner %d %d %v", n, input, e)
	}
}

func TestInterruptedCollectionKeepsOnlyReauthenticatedCodexPrefix(t *testing.T) {
	for _, mode := range []string{"scheduled", "preparation"} {
		t.Run(mode, func(t *testing.T) {
			for _, kind := range []string{"append", "incomplete", "rewrite", "deleted"} {
				t.Run(kind, func(t *testing.T) {
					ctx := context.Background()
					store, _, src := fixture(t)
					appendLines(t, src.Path, meta, started, complete)
					if out, err := Collect(ctx, store, src); err != nil || out.Status != "complete" {
						t.Fatal(err)
					}
					id, _ := store.SourceID(src.Harness, src.Type, src.Path)
					before, _, _ := store.Cursor(ctx, id)
					if before.SourceIdentity == "" {
						t.Skip("filesystem identity unavailable")
					}
					switch kind {
					case "append":
						appendLines(t, src.Path, usage)
					case "incomplete":
						f, err := os.OpenFile(src.Path, os.O_APPEND|os.O_WRONLY, 0600)
						if err != nil {
							t.Fatal(err)
						}
						if _, err = f.WriteString(usage); err != nil {
							t.Fatal(err)
						}
						f.Close()
					case "rewrite":
						if err := os.WriteFile(src.Path, []byte(strings.Replace(meta, "private", "changed", 1)+"\n"+started+"\n"+complete+"\n"+usage+"\n"), 0600); err != nil {
							t.Fatal(err)
						}
					case "deleted":
						if err := os.Remove(src.Path); err != nil {
							t.Fatal(err)
						}
					}
					reader := func(context.Context, ai.LocalActivitySource, ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
						return ai.LocalActivityRead{}, errors.New("source changed during read")
					}
					out, err := collectWithReaderPolicy(ctx, store, src, reader, mode == "scheduled")
					after, _, _ := store.Cursor(ctx, id)
					if err == nil || out.Status != "partial" {
						t.Fatal("failed scan hidden")
					}
					if want := kind == "append" || kind == "incomplete"; (before == after) != want {
						t.Fatalf("cursor %s want intact=%t", after.Status, want)
					}
				})
			}
		})
	}
}

func TestClaudeNativeReplyChainAcrossCollections(t *testing.T) {
	s, path, src := fixture(t)
	src.Harness = "claude"
	appendLines(t, src.Path,
		`{"type":"user","uuid":"u","timestamp":"2026-01-01T00:00:01Z","sessionId":"s","message":{"role":"user","content":"test"}}`,
		`{"type":"assistant","uuid":"a","parentUuid":"u","timestamp":"2026-01-01T00:00:02Z","sessionId":"s","message":{"id":"msg_1","model":"claude-opus-4","stop_reason":"tool_use","role":"assistant","usage":{"input_tokens":7}}}`)
	if _, e := Collect(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	appendLines(t, src.Path,
		`{"type":"user","uuid":"t","parentUuid":"a","timestamp":"2026-01-01T00:00:03Z","sessionId":"s","message":{"role":"user","content":[{"type":"tool_result"}]}}`,
		`{"type":"assistant","uuid":"b","parentUuid":"t","timestamp":"2026-01-01T00:00:04Z","sessionId":"s","message":{"id":"msg_2","model":"claude-opus-4","stop_reason":"end_turn","role":"assistant","usage":{"input_tokens":7,"cache_creation_input_tokens":3,"cache_read_input_tokens":4,"output_tokens":5}}}`)
	if _, e := Collect(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var n int
	if e = db.QueryRow(`SELECT count(*) FROM observations a JOIN observations t ON t.turn_id=a.node_id JOIN observations b ON b.turn_id=t.node_id JOIN usage_events u ON u.turn_id=b.turn_id WHERE a.completed_ms IS NULL AND t.role='tool' AND b.completed_ms=b.timestamp_ms AND u.input_tokens=10 AND u.cache_write_tokens=3 AND u.model='claude-opus-4'`).Scan(&n); e != nil || n != 1 {
		t.Fatal("missing reply lineage", e, n)
	}
}

func TestEnrichStoredClaudeThinkingOnce(t *testing.T) {
	s, path, src := fixture(t)
	src.Harness = "claude"
	appendLines(t, src.Path, `{"type":"user","uuid":"prompt","timestamp":"2026-11-25T10:00:00Z","sessionId":"session-a","message":{"role":"user","content":"fix a bug"}}`,
		`{"type":"attachment","timestamp":"2026-11-25T09:59:59.999Z","sessionId":"session-a","uuid":"meta","parentUuid":"prompt","attachment":{"type":"environment","text":"private"}}`,
		`{"type":"attachment","isSidechain":true,"timestamp":"2026-11-25T10:00:01Z","sessionId":"session-a","uuid":"no","parentUuid":"meta"}`,
		`{"type":"system","subtype":"informational","tag":"auto_compact_window","timestamp":"2026-11-25T10:00:01Z","sessionId":"session-a","uuid":"link","parentUuid":"meta"}`,
		`{"type":"assistant","uuid":"response","parentUuid":"link","timestamp":"2026-11-25T10:00:02Z","sessionId":"session-a","message":{"id":"msg-1","role":"assistant","usage":{"input_tokens":10,"output_tokens":8,"output_tokens_details":{"thinking_tokens":3}}}}`)
	ctx := context.Background()
	legacy := func(ctx context.Context, src ai.LocalActivitySource, c ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		page, err := ai.ReadLocalClaudeSource(ctx, src, c)
		old := page.Records[:0]
		for _, v := range page.Records {
			if v.Kind != "lineage" {
				old = append(old, v)
			}
		}
		page.Records = old
		for _, v := range page.Records {
			if v.Usage != nil {
				v.Usage.Reasoning = nil
			}
		}
		return page, err
	}
	if _, err := collectWithReader(ctx, s, src, legacy); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := Collect(ctx, s, src); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n, o, r int
	if err = db.QueryRow("select count(*) from observations where kind='lineage' and node_id is not null and role=''").Scan(&n); err != nil || n != 2 {
		t.Fatal("missing or duplicated links", n, err)
	}
	if err = db.QueryRow("select count(*),sum(output_tokens),sum(reasoning_tokens) from usage_events").Scan(&n, &o, &r); err != nil || n != 1 || o != 8 || r != 3 {
		t.Fatal(err, n, o, r)
	}
}

func TestNativeCollectionProgressAcrossBoundedWakes(t *testing.T) {
	s, _, src := fixture(t)
	ctx := context.Background()
	source, err := s.SourceID(src.Harness, src.Type, src.Path)
	if err != nil {
		t.Fatal(err)
	}
	lines := make([]string, 20008)
	lines[0] = meta
	for i := 1; i < len(lines); i++ {
		lines[i] = started
	}
	appendLines(t, src.Path, lines...)
	var previous int64
	for wake := 0; wake < 3; wake++ {
		out, err := Collect(ctx, s, src)
		cursor, found, cursorErr := s.Cursor(ctx, source)
		if cursorErr != nil || !found || cursor.Offset <= previous || out.CommittedBytes != cursor.Offset || out.AdvancedBytes != cursor.Offset-previous {
			t.Fatalf("wake %d: cursor %+v outcome %+v error %v", wake, cursor, out, cursorErr)
		}
		if wake < 2 && (!errors.Is(err, ai.ErrClockoliJSONLBudget) || out.UnreadBytes <= 0 || cursor.Status != "complete") {
			t.Fatalf("wake %d: bounded progress unavailable: %+v %v", wake, out, err)
		}
		if wake == 2 && (err != nil || out.Status != "complete" || out.UnreadBytes != 0) {
			t.Fatalf("EOF: %+v %v", out, err)
		}
		previous = cursor.Offset
	}
	before := summary(t, s)
	if out, err := Collect(ctx, s, src); err != nil || out.Observations != 0 || out.AdvancedBytes != 0 || summary(t, s).Observations != before.Observations {
		t.Fatalf("EOF replay: %+v %v", out, err)
	}
}

func TestCollectionReportsUnfinishedRecordWithoutBlockingPrefix(t *testing.T) {
	s, _, src := fixture(t)
	ctx := context.Background()
	appendLines(t, src.Path, meta, started)
	if _, err := Collect(ctx, s, src); err != nil {
		t.Fatal(err)
	}
	prefix := summary(t, s)
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+started+"\n"+complete), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := Collect(ctx, s, src)
	if err != nil || out.ErrorCode != "record_incomplete" || out.UnreadBytes != int64(len(complete)) || out.AdvancedBytes != 0 || summary(t, s).Observations != prefix.Observations {
		t.Fatalf("partial append: %+v %v", out, err)
	}
	if err := os.WriteFile(src.Path, []byte(meta+"\n"+started+"\n"+complete+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = Collect(ctx, s, src)
	if err != nil || out.Status != "complete" || out.Observations != 1 || summary(t, s).Observations != prefix.Observations+1 {
		t.Fatalf("completed append: %+v %v", out, err)
	}
}
