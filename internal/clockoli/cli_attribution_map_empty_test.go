package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestAutomaticEmptyNativeSourceCompletesAndAppendReopens(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "missing-claude"))
	path := filepath.Join(root, "codex", "sessions", "2026", "12", "01", "metadata.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"synthetic-session"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	source := ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}
	out, err := activitycollect.Collect(ctx, store, source)
	if err != nil || out.Status != "complete" || out.Observations != 0 {
		t.Fatalf("metadata-only collection: %+v %v", out, err)
	}
	allowed := map[string]bool{"codex\x00" + path: true}
	p, err := newAutomaticProgress(ctx, root, "synthetic time context", allowed, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	selected := map[string]bool{"codex": true}
	inventory := map[string]attributionsource.Entry{"C1": {Agent: "codex", SourcePath: path, NativeSessionID: "synthetic-session"}}
	emptyCollected, err := noEligibleCollectedActivity(ctx, store, filepath.Join(root, "activity.sqlite"), inventory, "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z")
	if err != nil || !emptyCollected {
		t.Fatalf("metadata-only collected cohort: %t %v", emptyCollected, err)
	}
	// A selected Hermes session names a sealed snapshot, not the live source
	// path used by collection. A zero lookup under the seal is not evidence
	// that the live collected source has no in-cohort observations.
	hermes := map[string]attributionsource.Entry{"H1": {Agent: "hermes", NativeSessionID: "synthetic-hermes"}}
	emptyCollected, err = noEligibleCollectedActivity(ctx, store, filepath.Join(root, "activity.sqlite"), hermes, "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z")
	if err == nil || emptyCollected {
		t.Fatalf("unbound Hermes live source claimed empty: %t %v", emptyCollected, err)
	}
	mapped, deferred, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, selected, 32, allowed, 0, p.done, p.root)
	if err != nil || len(mapped) != 0 || deferred != 1 {
		t.Fatalf("metadata-only map: %d %d %v", len(mapped), deferred, err)
	}
	empty, err := automaticEmptySourceMapEntries(ctx, p, allowed)
	if err != nil || len(empty) != 1 {
		t.Fatalf("verified empty map: %d %v", len(empty), err)
	}
	if err := p.commit(empty); err != nil {
		t.Fatal(err)
	}
	completed, err := p.done(attributionsource.Entry{Agent: "codex", SourcePath: path})
	if err != nil || !completed {
		t.Fatalf("empty source not completed: %t %v", completed, err)
	}
	mapped, deferred, err = automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, selected, 32, allowed, 0, p.done, p.root)
	if err != nil || len(mapped) != 0 || deferred != 0 {
		t.Fatalf("metadata-only repeat: %d %d %v", len(mapped), deferred, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"type":"event_msg","timestamp":"2026-12-01T10:01:00Z","payload":{"type":"user_message","text":"synthetic task"}}` + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	out, err = activitycollect.Collect(ctx, store, source)
	if err != nil || out.Status != "complete" || out.Observations == 0 {
		t.Fatalf("appended activity: %+v %v", out, err)
	}
	emptyCollected, err = noEligibleCollectedActivity(ctx, store, filepath.Join(root, "activity.sqlite"), inventory, "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z")
	if err != nil || emptyCollected {
		t.Fatalf("eligible collected activity must block empty completion: %t %v", emptyCollected, err)
	}
	changed, err := newAutomaticProgress(ctx, root, "synthetic time context", allowed, "")
	if err != nil {
		t.Fatal(err)
	}
	defer changed.close()
	completed, err = changed.done(attributionsource.Entry{Agent: "codex", SourcePath: path})
	if err != nil || completed {
		t.Fatalf("appended activity retained no-evidence marker: %t %v", completed, err)
	}
	mapped, deferred, err = automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, selected, 32, allowed, 0, changed.done, changed.root)
	if err != nil || len(mapped) != 1 || deferred != 0 {
		t.Fatalf("appended source not mapped: %d %d %v", len(mapped), deferred, err)
	}
}
