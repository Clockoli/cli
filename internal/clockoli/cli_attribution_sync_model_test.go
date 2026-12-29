package clockoli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestAutomaticCodexModelDefaultAndUnsafeConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	got, err := automaticCodexModel()
	if err != nil || got != attributionprovider.CodexCLIDefaultModel {
		t.Fatal("missing config must choose default sentinel")
	}
	config := filepath.Join(root, "config.toml")
	for _, body := range []string{"", "sandbox_mode = 'read-only'\n"} {
		if err := os.WriteFile(config, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		got, err = automaticCodexModel()
		if err != nil || got != attributionprovider.CodexCLIDefaultModel {
			t.Fatal("missing model must choose default sentinel")
		}
	}
	for _, body := range []string{"model = [", "model = 'bad model'", "model = \"a\\n\""} {
		if err := os.WriteFile(config, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := automaticCodexModel(); err == nil {
			t.Fatal("unsafe config accepted")
		}
	}
}
