package clockoli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestAutomaticEmptyMapCannotCompleteUncheckedClaudePhysicalIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, transcript string
		identityChecked  bool
		wantEmpty        int
		mutate           func(*automaticMapCheckpoint)
		wantError        bool
	}{
		{name: "legacy-mixed", transcript: `{"type":"progress","sessionId":"a"}` + "\n" + `{"type":"progress","sessionId":"b"}` + "\n" + `{"type":"progress","sessionId":"a"}` + "\n"},
		{name: "checked-single", transcript: `{"type":"progress","sessionId":"a"}` + "\n", identityChecked: true, wantEmpty: 1},
		{name: "checked-native-nul", transcript: `{"type":"progress","sessionId":"a"}` + "\n", identityChecked: true, mutate: func(cp *automaticMapCheckpoint) { cp.Native = "bad\x00id" }, wantError: true},
		{name: "checked-seed-nul", transcript: `{"type":"progress","sessionId":"a"}` + "\n", identityChecked: true, mutate: func(cp *automaticMapCheckpoint) { cp.SessionSeed = "bad\x00id" }, wantError: true},
		{name: "checked-native-seed-conflict", transcript: `{"type":"progress","sessionId":"a"}` + "\n", identityChecked: true, mutate: func(cp *automaticMapCheckpoint) { cp.Native = "other" }, wantError: true},
		{name: "checked-seed-unknown", transcript: `{"type":"progress","sessionId":"a"}` + "\n", identityChecked: true, mutate: func(cp *automaticMapCheckpoint) { cp.SeedKnown = false; cp.SessionSeed = "" }, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "claude", "projects", "p", "source.jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.transcript), 0600); err != nil {
				t.Fatal(err)
			}
			store, err := activitystore.Open(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
			out, err := activitycollect.Collect(ctx, store, source)
			if err != nil || out.Status != "complete" || out.Observations != 0 {
				t.Fatalf("metadata-only collection: %+v %v", out, err)
			}
			allowed := map[string]bool{"claude\x00" + path: true}
			progress, err := newAutomaticProgress(ctx, root, "synthetic time context", allowed, "")
			if err != nil {
				t.Fatal(err)
			}
			defer progress.close()
			if err := automaticMapRoot(progress.root); err != nil {
				t.Fatal(err)
			}
			read, err := ai.ReadLocalClaudeSource(ctx, source, ai.ClockoliJSONLCursor{})
			if err != nil || read.Partial {
				t.Fatalf("reader fixture: %v", err)
			}
			state := automaticMapStatePath(progress.root, "claude\x00"+path)
			checkpoint := automaticMapCheckpoint{Cursor: read.Cursor, Verification: read.Verification, SessionSeed: read.SessionSeed, SeedKnown: read.SessionSeedKnown, IdentityChecked: tc.identityChecked}
			if tc.mutate != nil {
				tc.mutate(&checkpoint)
			}
			if err := automaticMapSave(progress.root, state, checkpoint); err != nil {
				t.Fatal(err)
			}
			// This helper visits every allowed source, including one deferred by
			// the selection cap before its old map checkpoint could be replayed.
			empty, err := automaticEmptySourceMapEntries(ctx, progress, allowed)
			if tc.wantError {
				if !errors.Is(err, errAutomaticSourceMap) || len(empty) != 0 {
					t.Fatalf("malformed checked checkpoint must hard fail: count=%d err=%v", len(empty), err)
				}
				return
			}
			if err != nil || len(empty) != tc.wantEmpty {
				t.Fatalf("unchecked Claude wrongly completed: count=%d err=%v", len(empty), err)
			}
		})
	}
}
