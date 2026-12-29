package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestAutomaticProgressOldClaudeMarkerDoesNotSkipLegacyMapReplay(t *testing.T) {
	root := automaticProgressRoot(t)
	path := filepath.Join(root, "claude", "projects", "p", "source.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	a := `{"type":"user","timestamp":"2026-12-01T00:00:00Z","sessionId":"a","message":{"role":"user"}}` + "\n"
	mixed := a + `{"type":"progress","sessionId":"b"}` + "\n" + `{"type":"progress","sessionId":"a"}` + "\n"
	if err := os.WriteFile(path, []byte(a), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	progressRoot := filepath.Join(root, "progress")
	allowed := map[string]bool{"claude\x00" + path: true}
	selectMap := func(done func(attributionsource.Entry) (bool, error)) (map[string]attributionsource.Entry, int, error) {
		return automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"claude": true}, 1, allowed, 0, done, progressRoot)
	}
	if got, deferred, err := selectMap(nil); err != nil || deferred != 0 || len(got) != 1 {
		t.Fatalf("baseline map: %d %d %v", len(got), deferred, err)
	}
	if err := os.WriteFile(path, []byte(mixed), 0600); err != nil {
		t.Fatal(err)
	}
	read, err := ai.ReadLocalClaudeSource(context.Background(), ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}, ai.ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	state := automaticMapStatePath(progressRoot, "claude\x00"+path)
	var cp automaticMapCheckpoint
	if err := automaticMapLoad(state, &cp); err != nil {
		t.Fatal(err)
	}
	cp.Cursor, cp.Verification, cp.Native, cp.SessionSeed, cp.SeedKnown, cp.IdentityChecked = read.Cursor, read.Verification, "a", read.SessionSeed, read.SessionSeedKnown, false
	if err := automaticMapSave(progressRoot, state, cp); err != nil {
		t.Fatal(err)
	}
	automaticProgressFixture(t, root)
	p := &automaticProgress{root: filepath.Join(root, "matching-progress"), context: "scope", fingerprints: map[string]string{"claude\x00" + path: "fingerprint"}}
	if err := os.Mkdir(p.root, 0700); err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal([]string{p.context, "claude", path, "", "fingerprint"})
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(legacy)
	marker := hex.EncodeToString(hash[:])
	store, err := activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CommitAutomaticCompletion(context.Background(), marker); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.root, marker+".done"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	got, deferred, err := selectMap(p.done)
	if err != nil || deferred != 1 || len(got) != 0 {
		t.Fatalf("old completion bypassed mixed-ID replay: entries=%d deferred=%d err=%v", len(got), deferred, err)
	}
	if err := automaticMapLoad(state, &cp); err != nil || cp.Cursor.Offset >= int64(len(mixed)) {
		t.Fatalf("old map cursor survived replay: %+v %v", cp, err)
	}
	if _, err := os.Stat(filepath.Join(p.root, marker+".done")); err != nil {
		t.Fatalf("old marker removed: %v", err)
	}
}
