//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Synthetic only. This measures the bounded import-queue + observation path
// without reading real agent journals or a real Clockoli time repository.
func BenchmarkTimeMatchHistory(b *testing.B) {
	for _, size := range []int{1, 2000, 6000} {
		b.Run(fmt.Sprintf("entries=%d", size), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				dir := b.TempDir()
				store, err := Open(context.Background(), Options{ConfigDir: filepath.Join(dir, "private"), DBPath: filepath.Join(dir, "private", "activity.db")})
				if err != nil {
					b.Fatal(err)
				}
				entries := make([]TimeEntryInput, size)
				for j := range entries {
					entries[j] = timeInput(fmt.Sprintf("record-%d", j), int64(100+j*1000), int64(500+j*1000))
				}
				if _, err := store.ImportTime(context.Background(), "repo", "human", "actor", entries, true); err != nil {
					b.Fatal(err)
				}
				source, err := store.SourceID("hermes", "jsonl", filepath.Join(dir, "synthetic-source"))
				if err != nil {
					b.Fatal(err)
				}
				session := store.ScopedID("synthetic-session", "one")
				at := int64(100 + (size-1)*1000)
				if err := store.Apply(context.Background(), Batch{
					Source:       Source{ID: source, Harness: "hermes", Type: "jsonl", CursorState: CursorState{Generation: 1, Offset: 1, SourceSize: 1, Fingerprint: strings.Repeat("a", 64), Status: "complete"}},
					Sessions:     []Session{{ID: session, StartedMS: &at}},
					Observations: []Observation{{ID: store.ScopedID("synthetic-observation", "one"), SessionID: session, Kind: "message", TimestampMS: at}},
					Outcome:      ScanOutcome{Status: "complete"},
				}); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				_, err = store.ReconcileTime(context.Background(), 1, at+1000, 4096)
				b.StopTimer()
				if err != nil {
					b.Fatal(err)
				}
				store.Close()
			}
		})
	}
}

// A rolling window with no queued time ranges must not repeatedly rescan its
// already-processed prefix as the number of observations grows.
func BenchmarkTimeMatchRolling(b *testing.B) {
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		dir := b.TempDir()
		store, err := Open(context.Background(), Options{ConfigDir: filepath.Join(dir, "private"), DBPath: filepath.Join(dir, "private", "activity.db")})
		if err != nil {
			b.Fatal(err)
		}
		source, err := store.SourceID("hermes", "jsonl", filepath.Join(dir, "synthetic-source"))
		if err != nil {
			b.Fatal(err)
		}
		session := store.ScopedID("synthetic-session", "rolling")
		observations := make([]Observation, 2000)
		for j := range observations {
			observations[j] = Observation{ID: store.ScopedID("synthetic-observation", fmt.Sprint(j)), SessionID: session, Kind: "message", TimestampMS: int64(100 + j/10)}
		}
		at := int64(100)
		if err := store.Apply(context.Background(), Batch{
			Source:   Source{ID: source, Harness: "hermes", Type: "jsonl", CursorState: CursorState{Generation: 1, Offset: 1, SourceSize: 1, Fingerprint: strings.Repeat("a", 64), Status: "complete"}},
			Sessions: []Session{{ID: session, StartedMS: &at}}, Observations: observations, Outcome: ScanOutcome{Status: "complete"},
		}); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		result, err := store.ReconcileTime(context.Background(), 1, 1000, 4096)
		b.StopTimer()
		if err != nil || result.Processed != 2000 || result.Remaining != 0 {
			b.Fatalf("rolling match: %+v %v", result, err)
		}
		store.Close()
	}
}

// Dense overlap remains bounded by the distinct-task fail-closed limit. The
// setup is excluded so this measures candidate selection and writes only.
func BenchmarkTimeMatchDense(b *testing.B) {
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		dir := b.TempDir()
		store, err := Open(context.Background(), Options{ConfigDir: filepath.Join(dir, "private"), DBPath: filepath.Join(dir, "private", "activity.db")})
		if err != nil {
			b.Fatal(err)
		}
		entries := make([]TimeEntryInput, 1000)
		for j := range entries {
			entries[j] = timeInput(fmt.Sprintf("record-%d", j), 100, 200)
			entries[j].TaskURL = fmt.Sprintf("https://github.com/acme/project/issues/%d", j+1)
			entries[j].TaskID = "url:" + entries[j].TaskURL
		}
		if _, err := store.ImportTime(context.Background(), "repo", "human", "actor", entries, true); err != nil {
			b.Fatal(err)
		}
		source, err := store.SourceID("codex", "jsonl", filepath.Join(dir, "synthetic-source"))
		if err != nil {
			b.Fatal(err)
		}
		session := store.ScopedID("synthetic-session", "dense")
		if err := store.Apply(context.Background(), Batch{
			Source:       Source{ID: source, Harness: "codex", Type: "jsonl", CursorState: CursorState{Generation: 1, Offset: 1, SourceSize: 1, Fingerprint: strings.Repeat("a", 64), Status: "complete"}},
			Sessions:     []Session{{ID: session}},
			Observations: []Observation{{ID: store.ScopedID("synthetic-observation", "dense"), SessionID: session, Kind: "message", TimestampMS: 125}},
			Outcome:      ScanOutcome{Status: "complete"},
		}); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		result, err := store.ReconcileTime(context.Background(), 100, 200, 4096)
		b.StopTimer()
		if err != nil || result.Remaining != 0 {
			b.Fatalf("dense match: %+v %v", result, err)
		}
		store.Close()
	}
}
