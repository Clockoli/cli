package activitycollect

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/pkg/ai"
)

// A windowed replacement must not delete published observations or usage
// outside that window merely because the reader replayed a new generation.
func TestDateRangeResetPreservesPublishedHistoryAndCursor(t *testing.T) {
	store, _, source := fixture(t)
	ctx := context.Background()
	start := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	oldMeta := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"synthetic-session","cwd":"synthetic-project"}}`
	oldStart := `{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"synthetic-turn"}}`
	oldUsage := `{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":13,"output_tokens":5}}}}`
	appendLines(t, source.Path, oldMeta, oldStart, oldUsage)
	if out, err := Collect(ctx, store, source); err != nil || out.Status != "complete" {
		t.Fatalf("seed: %+v %v", out, err)
	}
	before := summary(t, store)
	if before.Observations == 0 || before.UsageEvents == 0 {
		t.Fatalf("fixture missing published history: %+v", before)
	}
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		t.Fatal(err)
	}
	prior, _, err := store.Cursor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	newMeta := `{"timestamp":"2026-12-05T00:00:00Z","type":"session_meta","payload":{"id":"new-session","cwd":"synthetic-project"}}`
	newStart := `{"timestamp":"2026-12-05T00:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"new-turn"}}`
	if err := os.WriteFile(source.Path, []byte(newMeta+"\n"+newStart+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		out, err := CollectDateRange(ctx, store, source, start, end)
		now, exists, cursorErr := store.Cursor(ctx, id)
		after := summary(t, store)
		if err == nil || out.Status != "partial" || out.ErrorCode != "unknown" || !exists || cursorErr != nil ||
			now.Generation != prior.Generation || now.Offset != prior.Offset || now.Fingerprint != prior.Fingerprint || now.SourceIdentity != prior.SourceIdentity ||
			after.Observations != before.Observations || after.UsageEvents != before.UsageEvents {
			t.Fatalf("windowed reset %d erased history or advanced cursor: out=%+v err=%v cursor=%+v cursorErr=%v before=%+v after=%+v", i, out, err, now, cursorErr, before, after)
		}
	}
	if out, err := Collect(ctx, store, source); err != nil || out.Status != "complete" || summary(t, store).Observations == before.Observations {
		t.Fatalf("full replacement should remain available: out=%+v err=%v", out, err)
	}
}

func TestDateRangeDoesNotPromoteUnwindowedStagedReplacement(t *testing.T) {
	store, _, source := fixture(t)
	ctx := context.Background()
	appendLines(t, source.Path, meta, started, usage)
	if out, err := Collect(ctx, store, source); err != nil || out.Status != "complete" {
		t.Fatalf("seed: %+v %v", out, err)
	}
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		t.Fatal(err)
	}
	prior, _, err := store.Cursor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	before := summary(t, store)
	// Leave behind an unwindowed private replacement stage at EOF.
	changed := strings.Replace(started, "00:00:01Z", "00:00:02Z", 1)
	if err := os.WriteFile(source.Path, []byte(meta+"\n"+changed+"\n"+usage+"\n"+complete+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := collectWithReader(ctx, store, source, func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		read, readErr := ai.ReadLocalCodexSource(ctx, source, cursor)
		if readErr != nil {
			return read, readErr
		}
		read.Partial = true
		return read, ai.ErrClockoliJSONLBudget
	})
	if !errors.Is(err, ai.ErrClockoliJSONLBudget) || out.Status != "partial" {
		t.Fatalf("stage: %+v %v", out, err)
	}
	stage, staged, err := store.Stage(ctx, id)
	if err != nil || !staged {
		t.Fatalf("missing stage: %v", err)
	}
	start := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	out, err = CollectDateRange(ctx, store, source, start, end)
	current, exists, cursorErr := store.Cursor(ctx, id)
	stillStage, stillStaged, stageErr := store.Stage(ctx, id)
	after := summary(t, store)
	if err == nil || out.Status != "partial" || !exists || cursorErr != nil || current != prior || !stillStaged || stageErr != nil || stillStage != stage || after.Observations != before.Observations || after.UsageEvents != before.UsageEvents {
		t.Fatalf("staged replacement published in window: out=%+v err=%v cursor=%+v stageErr=%v before=%+v after=%+v", out, err, current, stageErr, before, after)
	}
}

func TestWindowAppendPreservesCommittedPrefixBetweenPages(t *testing.T) {
	s, _, src := fixture(t)
	ctx := context.Background()
	start, end := time.Unix(0, 0).UTC(), time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	appendLines(t, src.Path, meta, started)
	if _, e := CollectDateRange(ctx, s, src, start, end); e != nil {
		t.Fatal(e)
	}
	appendLines(t, src.Path, strings.Repeat("{}\n", 9999)+"{}", complete)
	first, e := CollectDateRange(ctx, s, src, start, end)
	if !errors.Is(e, ai.ErrClockoliJSONLBudget) || first.Status != "partial" {
		t.Fatalf("page one: %+v %v", first, e)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	c, ok, e := s.Cursor(ctx, id)
	if e != nil || !ok || c.Status != "complete" || c.Offset != c.SourceSize {
		t.Fatal("lost verified prefix")
	}
	if verified, _ := VerifiedJSONLSource(ctx, s, src, c); verified {
		t.Fatal("prefix is not physical EOF")
	}
	for i := 0; i < 2; i++ {
		out, e := CollectDateRange(ctx, s, src, start, end)
		if e != nil || out.Status != "complete" || summary(t, s).Observations != 2 {
			t.Fatalf("page replay: %+v %v", out, e)
		}
	}
}
