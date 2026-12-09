package clockoli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAttributionConsentRejectsUnsafeExistingDirectory(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(root, "shared")
	if err := os.Mkdir(shared, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "history-consent-v1.json"), []byte("{\"version\":1,\"history\":true}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, parent := range []string{shared, filepath.Join(root, "alias")} {
		if parent != shared {
			if err := os.Symlink(shared, parent); err != nil {
				t.Fatal(err)
			}
		}
		if allowed, err := attributionHistoryConsent(filepath.Join(parent, "history-consent-v1.json"), false); err == nil || allowed {
			t.Fatal("accepted consent from an unsafe or aliased directory")
		}
	}
}
