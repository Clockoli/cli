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

func TestAutomaticWindowSourceScheduleDefersWithoutCompletingHistory(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "claude", "projects", "project", "activity.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	old := []byte(`{"type":"user","timestamp":"2026-11-01T10:00:00Z","sessionId":"native","message":{"role":"user","content":"old"}}` + "\n")
	recent := []byte(`{"type":"user","timestamp":"2026-12-10T10:00:00Z","sessionId":"native","message":{"role":"user","content":"new"}}` + "\n")
	collect := func(body []byte) {
		t.Helper()
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
		result, err := activitycollect.Collect(ctx, store, source)
		if err != nil || result.Status != "complete" {
			t.Fatalf("collect: %+v %v", result, err)
		}
	}
	allowed := map[string]bool{"claude\x00" + path: true}
	windowStart, windowEnd := "2026-12-09T00:00:00Z", "2026-12-11T00:00:00Z"
	check := func(want int) {
		t.Helper()
		p, err := newAutomaticProgress(ctx, root, "synthetic scope", allowed, "")
		if err != nil {
			t.Fatal(err)
		}
		defer p.close()
		eligible, deferred, err := automaticWindowSourceSchedule(ctx, p, allowed, windowStart, windowEnd)
		if err != nil || len(eligible) != want || deferred != 1-want {
			t.Fatalf("eligible=%d deferred=%d err=%v want=%d", len(eligible), deferred, err, want)
		}
		if len(eligible) == 0 {
			if _, ok := eligible["claude\x00"+path]; ok {
				t.Fatal("empty source admitted")
			}
			mapped, extra, err := automaticSelectedSourceMapCursorProgress(ctx, "", 32<<20, map[string]bool{"claude": true}, 1, eligible, 0, p.done, p.root)
			if err != nil || len(mapped) != 0 || extra != 0 {
				t.Fatalf("no-window source spent mapping slot: map=%d extra=%d err=%v", len(mapped), extra, err)
			}
			finished, err := p.done(attributionsource.Entry{Agent: "claude", SourcePath: path, NativeSessionID: "native"})
			if err != nil || finished {
				t.Fatalf("historical source completed: %t %v", finished, err)
			}
		}
	}
	collect(old)
	check(0)
	check(0) // restart retains historical reconciliation
	changedOld := []byte(`{"type":"user","timestamp":"2026-11-01T10:00:00Z","sessionId":"native","message":{"role":"user","content":"changed history"}}` + "\n")
	collect(changedOld)
	check(0) // historical rewrite is pending, never matching-complete
	collect([]byte{})
	check(0) // source deletion of old evidence is still pending
	collect(append(append([]byte{}, old...), recent...))
	check(1)
	collect(old)
	check(0) // historical deletion cannot become completion
	collect(append(append([]byte{}, old...), recent...))
	check(1)
	collect(append([]byte{}, recent...))
	check(1) // historical edit/deletion with current activity remains eligible
	id, err := store.SourceID("claude", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	cursor, ok, err := store.Cursor(ctx, id)
	if err != nil || !ok {
		t.Fatal(err)
	}
	partial := cursor
	partial.Status = "partial"
	if err := store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "claude", Type: "jsonl", CursorState: partial}, Expected: &cursor, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "io"}}); err != nil {
		t.Fatal(err)
	}
	// An invalid or incomplete store cursor must not be admitted even when rows exist.
	if p, err := newAutomaticProgress(ctx, root, "synthetic scope", allowed, ""); err == nil {
		p.close()
		t.Fatal("partial cursor was accepted")
	}
}

func TestCodexSessionFilter(t *testing.T) {
	for _, s := range []string{"", "../other", "abc", "/private/path", "00000000-0000-0000-0000-00000000000g"} {
		if validCodexSession(s) {
			t.Fatal("invalid selector", s)
		}
	}
	if !validCodexSession("12345678-1234-1234-1234-123456789012") {
		t.Fatal("native uuid")
	}
}
