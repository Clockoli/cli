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
)

func TestAutomaticProgressLegacyClaudeCompletionReopensOnlyClaude(t *testing.T) {
	root := automaticProgressRoot(t)
	automaticProgressFixture(t, root)
	p := &automaticProgress{root: filepath.Join(root, "matching-progress"), context: "fixed-scope", fingerprints: map[string]string{
		"claude\x00/synthetic-claude": "claude-fingerprint",
		"codex\x00/synthetic-codex":   "codex-fingerprint",
	}}
	entries := []attributionsource.Entry{
		{Agent: "claude", SourcePath: "/synthetic-claude", NativeSessionID: "native-claude"},
		{Agent: "codex", SourcePath: "/synthetic-codex", NativeSessionID: "native-codex"},
	}
	if err := os.Mkdir(p.root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	var legacyMarkers []string
	for _, entry := range entries {
		body, err := json.Marshal([]string{p.context, entry.Agent, entry.SourcePath, "", p.fingerprints[entry.Agent+"\x00"+entry.SourcePath]})
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(body)
		marker := hex.EncodeToString(hash[:])
		legacyMarkers = append(legacyMarkers, marker)
		if err := store.CommitAutomaticCompletion(context.Background(), marker); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p.root, marker+".done"), []byte("1"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		got, err := p.done(entry)
		want := entry.Agent == "codex"
		if err != nil || got != want {
			t.Fatalf("%s old completion: done=%t want=%t err=%v", entry.Agent, got, want, err)
		}
	}
	if err := p.commit(map[string]attributionsource.Entry{"claude": entries[0]}); err != nil {
		t.Fatal(err)
	}
	if got, err := p.done(entries[0]); err != nil || !got {
		t.Fatalf("revalidated Claude completion: %t %v", got, err)
	}
	if got, err := p.done(entries[1]); err != nil || !got {
		t.Fatalf("Codex completion churned: %t %v", got, err)
	}
	check, err := activitystore.OpenExisting(context.Background(), activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	for _, marker := range legacyMarkers {
		if found, err := check.AutomaticCompletion(context.Background(), marker); err != nil || !found {
			t.Fatalf("old DB completion deleted: %t %v", found, err)
		}
		if _, err := os.Stat(filepath.Join(p.root, marker+".done")); err != nil {
			t.Fatalf("old file completion deleted: %v", err)
		}
	}
}
