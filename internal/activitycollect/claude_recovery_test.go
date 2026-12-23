package activitycollect

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestClaudeRecoverySamePathRequiresIdenticalCommittedBytes(t *testing.T) {
	for _, replacement := range []string{"identical", "changed", "truncated"} {
		t.Run(replacement, func(t *testing.T) {
			ctx := context.Background()
			store, _, source := fixture(t)
			defer store.Close()
			source.Harness = "claude"
			const first = `{"type":"user","timestamp":"2026-01-01T00:00:01Z","sessionId":"same-session","uuid":"first","message":{"role":"user","content":"first"}}`
			const next = `{"type":"user","timestamp":"2026-01-01T00:00:02Z","sessionId":"same-session","uuid":"next","message":{"role":"user","content":"next"}}`
			appendLines(t, source.Path, first)
			if outcome, err := Collect(ctx, store, source); err != nil || outcome.Observations != 1 {
				t.Fatalf("initial collection: %+v, %v", outcome, err)
			}
			id, err := store.SourceID(source.Harness, source.Type, source.Path)
			if err != nil {
				t.Fatal(err)
			}
			prior, _, err := store.Cursor(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			body := first + "\n" + next + "\n"
			switch replacement {
			case "changed":
				body = strings.Replace(body, "first", "other", 1)
			case "truncated":
				body = ""
			}
			if err := os.Rename(source.Path, source.Path+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(source.Path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			outcome, err := CollectDateRange(ctx, store, source, from, from.Add(time.Hour))
			recovered, _, cursorErr := store.Cursor(ctx, id)
			if cursorErr != nil {
				t.Fatal(cursorErr)
			}
			if replacement != "identical" {
				if err == nil || recovered.SourceIdentity != prior.SourceIdentity || summary(t, store).Observations != 1 {
					t.Fatalf("unverified replacement changed history: %+v, %v", outcome, err)
				}
				return
			}
			if err != nil || outcome.Status != "complete" || recovered.SourceIdentity == prior.SourceIdentity ||
				recovered.Generation != prior.Generation || recovered.Fingerprint != prior.Fingerprint || recovered.Offset != prior.Offset {
				t.Fatalf("historical cursor did not rebind: %+v, %v", outcome, err)
			}
			for range 2 {
				if _, err := CollectDateRange(ctx, store, source, from, from.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			if got := summary(t, store).Observations; got != 2 {
				t.Fatalf("expected one old and one new observation, got %d", got)
			}
		})
	}
}
