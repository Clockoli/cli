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

func TestAutomaticClaudeOwnershipAcrossCompletedAndUnvisitedFiles(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	paths := []string{
		filepath.Join(root, "claude", "projects", "p", "completed.jsonl"),
		filepath.Join(root, "claude", "projects", "p", "selected.jsonl"),
	}
	allowed := map[string]bool{}
	ctx := context.Background()
	store, err := activitystore.Open(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		body := `{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"shared","message":{"role":"user","content":"synthetic"}}` + "\n"
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
		outcome, err := activitycollect.Collect(ctx, store, source)
		if err != nil || outcome.Status != "complete" {
			t.Fatalf("synthetic collection: %v %v", outcome.Status, err)
		}
		allowed["claude\x00"+path] = true
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	progress, err := newAutomaticProgress(ctx, root, "synthetic context", allowed, "")
	if err != nil {
		t.Fatal(err)
	}
	defer progress.close()
	initial, deferred, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"claude": true}, 2, allowed, 0, nil, progress.root)
	if err != nil || deferred != 2 || len(initial) != 0 {
		t.Fatalf("initial verified cursors: %d %d %v", len(initial), deferred, err)
	}
	// Simulate a later batch in which the first file has a completion marker
	// and only the second is selected; both verified checkpoints still exist.
	selected := map[string]attributionsource.Entry{automaticSourceAlias("claude", paths[1]): {Agent: "claude", SourcePath: paths[1], NativeSessionID: "shared"}}
	filtered, blocked, err := automaticFilterClaudeNativeOwnership(ctx, progress, allowed, selected)
	if err != nil || !blocked || len(filtered) != 0 {
		t.Fatalf("previously completed native owner must block second file: %d blocked=%t err=%v", len(filtered), blocked, err)
	}
	filtered, blocked, err = automaticFilterClaudeNativeOwnership(ctx, progress, allowed, map[string]attributionsource.Entry{})
	if err != nil || !blocked || len(filtered) != 0 {
		t.Fatalf("two previously completed colliding files must not yield complete: %d blocked=%t err=%v", len(filtered), blocked, err)
	}
	if !automaticClaudeOwnershipCurrent(progress, allowed, nil, false) {
		t.Fatal("Claude collisions must not block a Codex-only publication")
	}
	third := filepath.Join(root, "claude", "projects", "p", "uncollected.jsonl")
	if err := os.WriteFile(third, []byte(`{"type":"progress","sessionId":"shared"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	filtered, blocked, err = automaticFilterClaudeNativeOwnership(ctx, progress, allowed, selected)
	if err != nil || !blocked || len(filtered) != 0 {
		t.Fatalf("source excluded by the complete-cursor filter must block ownership: %d blocked=%t err=%v", len(filtered), blocked, err)
	}
	if err := os.Remove(third); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(automaticMapStatePath(progress.root, "claude\x00"+paths[0])); err != nil {
		t.Fatal(err)
	}
	filtered, blocked, err = automaticFilterClaudeNativeOwnership(ctx, progress, allowed, selected)
	if err != nil || !blocked || len(filtered) != 0 {
		t.Fatalf("unvisited/capped source must block Claude ownership: %d blocked=%t err=%v", len(filtered), blocked, err)
	}
}

func TestAutomaticOwnershipHashRejectsGrowthBeyondCommittedSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	if err := os.WriteFile(path, []byte("committed\nappended\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := automaticHashSourceBounded(context.Background(), path, int64(len("committed\n"))); err == nil {
		t.Fatal("a growing source must not be hashed beyond its committed byte count")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := automaticHashSourceBounded(ctx, path, int64(len("committed\nappended\n"))); err == nil {
		t.Fatal("ownership hash ignored cancellation")
	}
}

func TestAutomaticSourceVerificationFallbackHonorsByteBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	if err := os.WriteFile(path, []byte("committed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	budget := int64(1)
	if automaticVerifiedJSONLHash(context.Background(), path, int64(len("committed\n")), "unused", &budget) || budget != 1 {
		t.Fatal("source verification exceeded its byte budget")
	}
	budget = int64(len("committed\n"))
	if automaticVerifiedJSONLHash(context.Background(), path, int64(len("committed\n")), "unused", &budget) || budget != 0 {
		t.Fatal("source verification did not charge its attempted hash")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	budget = int64(len("committed\n"))
	if automaticVerifiedJSONLHash(ctx, path, int64(len("committed\n")), "unused", &budget) {
		t.Fatal("source verification ignored cancellation")
	}
}

func TestAutomaticClaudeOwnershipRecheckedBeforePublication(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "claude", "projects", "p", "selected.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"unique","message":{"role":"user","content":"synthetic"}}` + "\n")
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	ctx := context.Background()
	store, err := activitystore.Open(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	if outcome, err := activitycollect.Collect(ctx, store, source); err != nil || outcome.Status != "complete" {
		t.Fatalf("synthetic collection: %v %v", outcome.Status, err)
	}
	allowed := map[string]bool{"claude\x00" + path: true}
	progress, err := newAutomaticProgress(ctx, root, "synthetic context", allowed, "")
	if err != nil {
		t.Fatal(err)
	}
	defer progress.close()
	selected, deferred, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"claude": true}, 1, allowed, 0, nil, progress.root)
	if err != nil || deferred != 0 || len(selected) != 1 || !automaticClaudeOwnershipCurrent(progress, allowed, selected, true) {
		t.Fatalf("unique source not ready for publication: %d %d %v", len(selected), deferred, err)
	}
	if !automaticClaudeOwnershipCurrent(progress, allowed, nil, true) {
		t.Fatal("verified unique completed source cannot return complete")
	}
	// Another physical file appears while inference is in flight; its unknown
	// checkpoint must prevent publication, not merely a later report marker.
	second := filepath.Join(filepath.Dir(path), "late.jsonl")
	if err := os.WriteFile(second, body, 0600); err != nil {
		t.Fatal(err)
	}
	if automaticClaudeOwnershipCurrent(progress, allowed, selected, true) {
		t.Fatal("new Claude owner was not detected at the publication gate")
	}
	if !automaticClaudeOwnershipCurrent(progress, allowed, selected, false) {
		t.Fatal("unselected Claude must not block Codex publication")
	}
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"other-a.jsonl", "other-b.jsonl"} {
		other := filepath.Join(filepath.Dir(path), name)
		otherBody := []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"shared","message":{"role":"user","content":"synthetic"}}` + "\n")
		if err := os.WriteFile(other, otherBody, 0600); err != nil {
			t.Fatal(err)
		}
		if outcome, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: other}); err != nil || outcome.Status != "complete" {
			t.Fatalf("other synthetic collection: %v %v", outcome.Status, err)
		}
		allowed["claude\x00"+other] = true
	}
	_, _, err = automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"claude": true}, 3, allowed, 0, nil, progress.root)
	if err != nil || !automaticClaudeOwnershipCurrent(progress, allowed, selected, true) {
		t.Fatalf("unrelated Claude collision blocked uniquely owned source: %v", err)
	}
}
