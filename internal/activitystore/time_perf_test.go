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
	for _, size := range []int{1, 2000} {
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
