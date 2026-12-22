package activitycollect

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestCodexRecoveryIdenticalReplacementAndAppend(t *testing.T) {
	ctx := context.Background()
	for _, variant := range []string{"identical", "appended", "partial-tail", "edited", "truncated"} {
		t.Run(variant, func(t *testing.T) {
			s, db, src := fixture(t)
			appendLines(t, src.Path, meta, started, usage, complete)
			if _, err := Collect(ctx, s, src); err != nil {
				t.Fatal(err)
			}
			id, _ := s.SourceID("codex", "jsonl", src.Path)
			old, _, _ := s.Cursor(ctx, id)
			oldCounts := summary(t, s)
			data, err := os.ReadFile(src.Path)
			if err != nil {
				t.Fatal(err)
			}
			switch variant {
			case "appended":
				data = append(data, []byte(usage+"\n")...)
			case "partial-tail":
				data = append(data, []byte(usage)...)
			case "edited":
				data = []byte(strings.Replace(string(data), "00:00:01Z", "00:00:02Z", 1))
			case "truncated":
				data = data[:len(data)-1]
			}
			if err := os.Rename(src.Path, src.Path+".previous"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(src.Path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = activitystore.Open(ctx, activitystore.Options{DBPath: db, ConfigDir: filepath.Join(filepath.Dir(db), "config")})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			out, err := CollectDateRange(ctx, s, src, from, from.Add(time.Hour))
			current, _, _ := s.Cursor(ctx, id)
			if variant == "edited" || variant == "truncated" {
				if err == nil || current.Status != "partial" || current.SourceIdentity != old.SourceIdentity {
					t.Fatalf("invalid replacement: %+v %+v %v", out, current, err)
				}
				return
			}
			if err != nil || out.Status != "complete" || current.Generation != old.Generation ||
				current.Fingerprint != old.Fingerprint || current.Offset != old.Offset || current.SourceIdentity == old.SourceIdentity {
				t.Fatalf("verified recovery: %+v %+v %v", out, current, err)
			}
			after := summary(t, s)
			if after.Observations != oldCounts.Observations || after.UsageEvents != oldCounts.UsageEvents {
				t.Fatal("rebind duplicated stored history")
			}
			for i := 0; i < 2; i++ {
				if _, err := CollectDateRange(ctx, s, src, from, from.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			expectedUsage := oldCounts.UsageEvents
			if variant == "appended" {
				expectedUsage++
			}
			if final := summary(t, s); final.UsageEvents != expectedUsage {
				t.Fatalf("suffix usage got %d, want %d", final.UsageEvents, expectedUsage)
			}
		})
	}
}

func TestCodexRecoveryRelocationAndCopiesShareSource(t *testing.T) {
	ctx := context.Background()
	s, db, original := fixture(t)
	appendLines(t, original.Path, meta, started, usage, complete)
	if _, err := Collect(ctx, s, original); err != nil {
		t.Fatal(err)
	}
	logical, _ := s.SourceID("codex", "jsonl", original.Path)
	initial, _, _ := s.Cursor(ctx, logical)
	copyBytes, err := os.ReadFile(original.Path)
	if err != nil {
		t.Fatal(err)
	}
	copyAt := func(name string, b []byte) ai.LocalActivitySource {
		copy := original
		copy.Path = filepath.Join(filepath.Dir(original.Path), name)
		if err := os.WriteFile(copy.Path, b, 0600); err != nil {
			t.Fatal(err)
		}
		return copy
	}
	copyOne := copyAt("relocated.jsonl", copyBytes)
	copyTwo := copyAt("another-copy.jsonl", copyBytes)
	wrong := copyAt("misleading.jsonl", []byte(strings.Replace(string(copyBytes), "00:00:01Z", "00:00:02Z", 1)))
	if _, err := ResolveCodexSource(ctx, s, wrong); err == nil {
		t.Fatal("native session ID alone claimed the source")
	}
	for _, source := range []ai.LocalActivitySource{copyOne, copyTwo} {
		if id, err := ResolveCodexSource(ctx, s, source); err != nil || id != logical {
			t.Fatalf("copy binding: %s %v", id, err)
		}
	}
	if cursor, _, _ := s.Cursor(ctx, logical); cursor != initial {
		t.Fatal("discovering a copy changed the bound file")
	}
	if err := os.Remove(original.Path); err != nil {
		t.Fatal(err)
	}
	if out, err := Collect(ctx, s, copyOne); err != nil || out.Status != "complete" {
		t.Fatalf("relocation: %+v %v", out, err)
	}
	if out, err := ReconcileMissing(ctx, s, "codex", []ai.LocalActivitySource{copyOne, copyTwo}); err != nil || out.Missing != 0 {
		t.Fatalf("reconcile relocation: %+v %v", out, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = activitystore.Open(ctx, activitystore.Options{DBPath: db, ConfigDir: filepath.Join(filepath.Dir(db), "config")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, source := range []ai.LocalActivitySource{copyOne, copyTwo} {
		if id, err := s.SourceID("codex", "jsonl", source.Path); err != nil || id != logical {
			t.Fatalf("durable alias: %s %v", id, err)
		}
	}
	if RankCodexSource(ctx, s, copyOne) >= RankCodexSource(ctx, s, copyTwo) {
		t.Fatal("bound file must precede additional copies")
	}
	if got := summary(t, s); got.UsageEvents != 1 || got.Sessions != 1 {
		t.Fatalf("duplicate resources after relocation: %+v", got)
	}
}
