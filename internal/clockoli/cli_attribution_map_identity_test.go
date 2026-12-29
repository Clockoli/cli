package clockoli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestMapPhysicalMetadataABALegacyCheckpoint(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "claude", "projects", "p", "source.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	a := `{"type":"user","timestamp":"2026-01-01T00:00:00Z","sessionId":"a","message":{"role":"user"}}` + "\n"
	b := `{"type":"progress","sessionId":"b"}` + "\n"
	back := `{"type":"progress","sessionId":"a"}` + "\n"
	if err := os.WriteFile(path, []byte(a), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	progress := filepath.Join(root, "progress")
	allowed := map[string]bool{"claude\x00" + path: true}
	selectMap := func() (int, int, error) {
		mapped, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"claude": true}, 1, allowed, 0, nil, progress)
		return len(mapped), deferred, err
	}
	count, deferred, err := selectMap()
	if err != nil || count != 1 || deferred != 0 {
		t.Fatalf("baseline %d %d %v", count, deferred, err)
	}
	state := automaticMapStatePath(progress, "claude\x00"+path)
	var cp automaticMapCheckpoint
	if err := automaticMapLoad(state, &cp); err != nil {
		t.Fatal(err)
	}
	// A pre-upgrade checkpoint at EOF must not publish on unchanged input.
	cp.IdentityChecked = false
	if err := os.WriteFile(path, []byte(a+b+back), 0600); err != nil {
		t.Fatal(err)
	}
	cp.Cursor = ai.ClockoliJSONLCursor{}
	cp.Verification = ai.ClockoliJSONLVerification{}
	cp.Native = ""
	cp.SessionSeed = ""
	cp.SeedKnown = false
	// Generate a legacy EOF checkpoint through a reader on the same physical bytes.
	read, err := ai.ReadLocalClaudeSource(context.Background(), ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}, ai.ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	cp.Cursor, cp.Verification, cp.Native, cp.SessionSeed, cp.SeedKnown = read.Cursor, read.Verification, "a", read.SessionSeed, read.SessionSeedKnown
	if err := automaticMapSave(progress, state, cp); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	bounded := int64(512)
	_, partial, err := automaticMapReadIncrement(context.Background(), progress, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}, info, &bounded)
	if err != nil || !partial {
		t.Fatalf("legacy replay must defer under small budget: %v %v", partial, err)
	}
	if err := automaticMapLoad(state, &cp); err != nil || cp.Cursor.Offset >= info.Size() {
		t.Fatalf("legacy EOF survived bounded restart: %+v %v", cp, err)
	}
	remaining := int64(32 << 20)
	_, _, err = automaticMapReadIncrement(context.Background(), progress, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}, info, &remaining)
	if !errors.Is(err, errAutomaticUnsupportedNativeLayout) {
		t.Fatalf("legacy EOF bypass: %v", err)
	}
	count, deferred, err = selectMap()
	if err != nil || count != 0 || deferred != 1 {
		t.Fatalf("mixed source complete: %d %d %v", count, deferred, err)
	}
	if err := automaticMapLoad(state, &cp); err != nil || cp.Cursor.Offset >= info.Size() {
		t.Fatalf("mixed EOF saved: %+v %v", cp, err)
	}
	strict, _, err := automaticSelectedSourceMapProgress(context.Background(), "", 32<<20, map[string]bool{"claude": true}, 1, allowed, 0, nil)
	if err == nil || strict != nil {
		t.Fatalf("strict map accepted A-B-A: %v", err)
	}
}
