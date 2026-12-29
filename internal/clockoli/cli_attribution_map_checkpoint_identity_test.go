package clockoli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestClaudeMapRejectsMalformedPersistedIdentityBeforeMixedDefer(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "claude", "projects", "p", "source.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","timestamp":"2026-01-01T00:00:00Z","sessionId":"valid","message":{"role":"user"}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	progress := filepath.Join(root, "progress")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	budget := int64(32 << 20)
	if _, partial, err := automaticMapReadIncrement(context.Background(), progress, source, info, &budget); err != nil || partial {
		t.Fatalf("baseline map: partial=%t err=%v", partial, err)
	}
	state := automaticMapStatePath(progress, "claude\x00"+path)
	var original automaticMapCheckpoint
	if err := automaticMapLoad(state, &original); err != nil || !original.IdentityChecked {
		t.Fatalf("baseline checkpoint: %v", err)
	}
	// An omitted ID on an appended message must not be lost by accepting an
	// inconsistent persisted lineage and advancing this map to EOF.
	appendLine := `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"id":"next","role":"assistant"}}` + "\n"
	if err := os.WriteFile(path, []byte(line+appendLine), 0600); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"native", "seed", "empty-seed", "different-native", "different-seed", "checked-unknown-seed"} {
		t.Run(field, func(t *testing.T) {
			bad := original
			switch field {
			case "native":
				bad.Native = "invalid\x00native"
			case "seed":
				bad.SessionSeed = "invalid\x00seed"
			case "empty-seed":
				bad.SessionSeed = ""
			case "different-native":
				bad.Native = "other"
			case "different-seed":
				bad.SessionSeed = "other"
			case "checked-unknown-seed":
				bad.SeedKnown = false
				bad.SessionSeed = ""
			}
			if err := automaticMapSave(progress, state, bad); err != nil {
				t.Fatal(err)
			}
			remaining := int64(32 << 20)
			_, _, err := automaticMapReadIncrement(context.Background(), progress, source, info, &remaining)
			if !errors.Is(err, errAutomaticSourceMap) || errors.Is(err, errAutomaticUnsupportedNativeLayout) {
				t.Fatalf("malformed checkpoint must fail hard: %v", err)
			}
			var retained automaticMapCheckpoint
			if err := automaticMapLoad(state, &retained); err != nil || retained != bad {
				t.Fatalf("malformed checkpoint overwritten: %v", err)
			}
		})
	}
}
