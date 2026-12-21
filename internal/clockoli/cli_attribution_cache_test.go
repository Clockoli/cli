package clockoli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func cacheTestFile(t *testing.T, path, text string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestAttributionCachePrunesOnlyDisposableWorkspaces(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(root, "cache")
	now := time.Now().Add(time.Minute)
	key := func(c string) string { return strings.Repeat(c, 32) }
	for i, c := range []string{"a", "b", "c", "d", "e", "f", "1", "2"} {
		dir := filepath.Join(cache, key(c))
		cacheTestFile(t, filepath.Join(dir, "manifest.json"), "preview", now.Add(time.Duration(i-24)*time.Hour))
		cacheTestFile(t, filepath.Join(dir, "port", "batch", "retrieval-frozen-v2.json"), "retrieval", now.Add(time.Duration(i-24)*time.Hour))
	}
	cacheTestFile(t, filepath.Join(cache, key("d"), "port", "batch", "validated-results.json"), "receipt", now)
	cacheTestFile(t, filepath.Join(cache, key("e"), "port", "batch", ".validated-results.incomplete"), "pending", now)
	cacheTestFile(t, filepath.Join(cache, ".incremental-index-v1", key("f")+".json"), "index", now)
	cacheTestFile(t, filepath.Join(cache, ".incremental-batches-v1", key("1"), "batch", ".validated-results.incomplete"), "split batch", now)
	cacheTestFile(t, filepath.Join(cache, key("2"), "unrecognized.txt"), "keep the whole workspace", now)
	cacheTestFile(t, filepath.Join(root, "activity.sqlite"), "ledger", now)
	cacheTestFile(t, filepath.Join(root, "strategy-d-attempts", "markers.json"), "semantic receipt", now)

	limits := attributionCacheLimits{bytes: 24 << 10, entries: 20, age: attributionCacheMaxAge}
	lock, err := lockAttributionCache(cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := pruneAttributionWorkspaces(cache, now, limits); err == nil {
		t.Fatal("maintenance acquired a cache already in use")
	}
	if _, err := os.Stat(filepath.Join(cache, key("a"))); err != nil {
		t.Fatal("maintenance removed a workspace without the lock")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pruneAttributionWorkspaces(cache, now, limits); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"a", "b"} {
		if _, err := os.Lstat(filepath.Join(cache, key(v))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("older disposable workspace %s survived byte pressure: %v", v, err)
		}
	}
	for _, v := range []string{"c", "d", "e", "f", "1", "2"} {
		if got, err := os.ReadFile(filepath.Join(cache, key(v), "manifest.json")); err != nil || string(got) != "preview" {
			t.Fatalf("retained workspace %s changed: %v", v, err)
		}
	}
	for path, want := range map[string]string{"activity.sqlite": "ledger", "strategy-d-attempts/markers.json": "semantic receipt"} {
		if got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path))); err != nil || string(got) != want {
			t.Fatalf("durable state changed: %v", err)
		}
	}
	if err := pruneAttributionWorkspaces(cache, now.Add(attributionCacheMaxAge+time.Hour), limits); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(cache, key("c"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired disposable workspace survived: %v", err)
	}
}

func TestAttributionCacheRejectsSymlinkedWorkspaceEntries(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cache := filepath.Join(root, "cache")
	workspace := filepath.Join(cache, strings.Repeat("a", 32))
	protected := filepath.Join(root, "activity.sqlite")
	cacheTestFile(t, protected, "do not touch", now)
	cacheTestFile(t, filepath.Join(workspace, "manifest.json"), "preview", now)
	if err := os.Symlink(protected, filepath.Join(workspace, "complete.json")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := pruneAttributionWorkspaces(cache, now, attributionCacheLimits{1, 1, 0}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(protected); err != nil || string(data) != "do not touch" {
		t.Fatalf("pruned through symlink: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "manifest.json")); err != nil {
		t.Fatal("unexpected workspace should be kept intact")
	}
}

func TestAttributionMaintenanceKeepsCurrentDiagnosticsAndRotation(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.Add(-31 * 24 * time.Hour)
	oldOp := filepath.Join(root, "operations", old.Format("2006-01-02")+"-1.json")
	today := filepath.Join(root, "operations", now.Format("2006-01-02")+"-1.json")
	span := filepath.Join(root, "strategy-d-map", "spans-"+strings.Repeat("a", 64)+".json")
	rotation := filepath.Join(root, "strategy-d-map", "aged-rotation.json")
	for _, name := range []string{oldOp, today, span, rotation} {
		cacheTestFile(t, name, "diagnostic", old)
	}
	if err := pruneAttributionArtifacts(root, now); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{oldOp, span} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expired generated file survived: %v", err)
		}
	}
	for _, name := range []string{today, rotation} {
		if _, err := os.Lstat(name); err != nil {
			t.Fatalf("current diagnostic or rotation checkpoint changed: %v", err)
		}
	}
}
