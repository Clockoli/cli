package activitycollect

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// An EOF cursor must not permanently discard a timestamp which only becomes
// eligible when the pinned sync cutoff advances on a later run.
func TestDateRangeFutureActivityBecomesEligibleWithoutSourceAppend(t *testing.T) {
	store, _, source := fixture(t)
	source.Harness = "claude"
	start := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	initialEnd := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	line := func(id string, timestamp time.Time) string {
		return fmt.Sprintf(`{"type":"user","sessionId":"synthetic","uuid":%q,"timestamp":%q,"message":{"role":"user","content":"synthetic"}}`, id, timestamp.Format(time.RFC3339))
	}
	appendLines(t, source.Path, line("current", initialEnd.Add(-time.Hour)), line("future", initialEnd.Add(time.Hour)))
	original, err := os.ReadFile(source.Path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := CollectDateRange(context.Background(), store, source, start, initialEnd)
	if err != nil || out.Status != "partial" || summary(t, store).Observations != 0 {
		t.Fatalf("initial future evidence must remain retryable: status=%s count=%d err=%v", out.Status, summary(t, store).Observations, err)
	}
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		t.Fatal(err)
	}
	cursor, exists, err := store.Cursor(context.Background(), id)
	if err != nil || !exists || cursor.Status != "partial" || cursor.Offset != 0 {
		t.Fatalf("future evidence cursor must not pass unread data: exists=%t status=%s offset=%d err=%v", exists, cursor.Status, cursor.Offset, err)
	}
	out, err = CollectDateRange(context.Background(), store, source, start, initialEnd)
	if err != nil || out.Status != "partial" || summary(t, store).Observations != 0 {
		t.Fatalf("same cutoff must remain partial: status=%s count=%d err=%v", out.Status, summary(t, store).Observations, err)
	}
	other := source
	other.Path += ".independent"
	appendLines(t, other.Path, line("independent", initialEnd.Add(-time.Hour)))
	out, err = CollectDateRange(context.Background(), store, other, start, initialEnd)
	if err != nil || out.Status != "complete" || summary(t, store).Observations != 1 {
		t.Fatalf("deferred source blocked independent source: status=%s count=%d err=%v", out.Status, summary(t, store).Observations, err)
	}
	out, err = CollectDateRange(context.Background(), store, source, start, initialEnd.Add(24*time.Hour))
	if err != nil || out.Status != "complete" || summary(t, store).Observations != 3 {
		t.Fatalf("expanded cutoff lost activity: status=%s count=%d err=%v", out.Status, summary(t, store).Observations, err)
	}
	cursor, exists, err = store.Cursor(context.Background(), id)
	if err != nil || !exists || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize {
		t.Fatalf("expanded cutoff must reach verified EOF: exists=%t status=%s err=%v", exists, cursor.Status, err)
	}
	actual, err := os.ReadFile(source.Path)
	if err != nil || !bytes.Equal(actual, original) {
		t.Fatalf("collection changed native source: err=%v", err)
	}
}

func TestDateRangeAppendedFutureKeepsCommittedPrefix(t *testing.T) {
	store, _, source := fixture(t)
	source.Harness = "claude"
	start := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	line := func(id string, timestamp time.Time) string {
		return fmt.Sprintf(`{"type":"user","sessionId":"synthetic","uuid":%q,"timestamp":%q,"message":{"role":"user","content":"synthetic"}}`, id, timestamp.Format(time.RFC3339))
	}
	appendLines(t, source.Path, line("current", end.Add(-time.Hour)))
	out, err := CollectDateRange(context.Background(), store, source, start, end)
	if err != nil || out.Status != "complete" || summary(t, store).Observations != 1 {
		t.Fatalf("initial committed prefix: status=%s count=%d err=%v", out.Status, summary(t, store).Observations, err)
	}
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		t.Fatal(err)
	}
	before, _, err := store.Cursor(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	appendLines(t, source.Path, line("future", end.Add(time.Hour)))
	out, err = CollectDateRange(context.Background(), store, source, start, end)
	after, _, cursorErr := store.Cursor(context.Background(), id)
	if err != nil || cursorErr != nil || out.Status != "partial" || after.Offset != before.Offset || summary(t, store).Observations != 1 {
		t.Fatalf("deferred append lost committed prefix or advanced cursor: status=%s count=%d err=%v cursorErr=%v", out.Status, summary(t, store).Observations, err, cursorErr)
	}
	out, err = CollectDateRange(context.Background(), store, source, start, end.Add(24*time.Hour))
	if err != nil || out.Status != "complete" || summary(t, store).Observations != 2 {
		t.Fatalf("expanded cutoff lost appended future: status=%s count=%d err=%v", out.Status, summary(t, store).Observations, err)
	}
}
