package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestAutomaticWindowSchedulePrioritizesEligibleSourceWithOneMapSlot(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	store, err := activitystore.Open(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	allowed := map[string]bool{}
	for _, item := range []struct{ name, date string }{{"old", "2026-11-01"}, {"recent", "2026-12-10"}} {
		path := filepath.Join(root, "claude", "projects", "project", item.name+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		line := []byte(`{"type":"user","timestamp":"` + item.date + `T10:00:00Z","sessionId":"` + item.name + `","message":{"role":"user","content":"synthetic"}}` + "\n")
		if err := os.WriteFile(path, line, 0600); err != nil {
			t.Fatal(err)
		}
		result, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path})
		if err != nil || result.Status != "complete" {
			t.Fatalf("collect: %+v %v", result, err)
		}
		allowed["claude\x00"+path] = true
	}
	p, err := newAutomaticProgress(ctx, root, "synthetic scope", allowed, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	eligible, deferred, err := automaticWindowSourceSchedule(ctx, p, allowed, "2026-12-09T00:00:00Z", "2026-12-11T00:00:00Z")
	if err != nil || len(eligible) != 1 || deferred != 1 {
		t.Fatalf("schedule: eligible=%d deferred=%d err=%v", len(eligible), deferred, err)
	}
	mapped, extra, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"claude": true}, 1, eligible, 0, p.done, p.root)
	if err != nil || len(mapped) != 1 || extra != 0 {
		t.Fatalf("map: entries=%d extra=%d err=%v", len(mapped), extra, err)
	}
	for _, entry := range mapped {
		if entry.NativeSessionID != "recent" {
			t.Fatalf("no-window source spent slot: %+v", entry)
		}
	}
}
