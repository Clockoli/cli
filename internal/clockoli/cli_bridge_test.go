package clockoli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/internal/privatefs"
)

func TestBridgeSetupPersistsSelectionForAutomaticRequests(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("APPDATA", filepath.Join(root, "config"))
	t.Setenv("CLOCKOLI_BRIDGE_DIR", "")
	if err := os.Unsetenv("CLOCKOLI_BRIDGE_DIR"); err != nil {
		t.Fatal(err)
	}

	defaultPath, previous, err := clockolitime.BridgeDirectory()
	if err != nil || previous {
		t.Fatalf("unexpected initial configuration: %q %t %v", defaultPath, previous, err)
	}
	var diag bytes.Buffer
	if configureBridge(strings.NewReader(""), "", &diag) {
		t.Fatal("an interrupted prompt unexpectedly saved a selection")
	}
	if _, configured, err := clockolitime.BridgeDirectory(); err != nil || configured {
		t.Fatalf("interrupted prompt changed configuration: %t %v", configured, err)
	}
	diag.Reset()
	if !configureBridge(strings.NewReader("\n"), "", &diag) || !strings.Contains(diag.String(), defaultPath) {
		t.Fatalf("default setup failed: %s", &diag)
	}
	if path, configured, err := clockolitime.BridgeDirectory(); err != nil || !configured || path != defaultPath {
		t.Fatalf("default choice not saved: %q %t %v", path, configured, err)
	}

	parent := filepath.Join(root, "private location")
	if err := privatefs.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(parent, "bridge")
	diag.Reset()
	if code := Run([]string{"attribution", "bridge", "setup", custom}, &diag, &diag); code != 0 {
		t.Fatalf("custom setup failed: %s", &diag)
	}
	if _, err := os.Stat(filepath.Join(custom, "request.json")); !os.IsNotExist(err) {
		t.Fatalf("setup itself should not request a snapshot: %v", err)
	}
	if path, configured, err := clockolitime.BridgeDirectory(); err != nil || !configured || path != custom {
		t.Fatalf("custom choice not saved: %q %t %v", path, configured, err)
	}
	// The automatic workflow resolves the saved path without a terminal.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := clockolitime.AwaitBridgeTransport(ctx); err == nil {
		t.Fatal("unexpected snapshot with no extension")
	}
	if _, err := os.Stat(filepath.Join(custom, "request.json")); err != nil {
		t.Fatalf("automatic request did not use the saved folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(defaultPath, "request.json")); !os.IsNotExist(err) {
		t.Fatalf("automatic request reached the previous folder: %v", err)
	}

	t.Setenv("CLOCKOLI_BRIDGE_DIR", defaultPath)
	if path, configured, err := clockolitime.BridgeDirectory(); err != nil || !configured || path != defaultPath {
		t.Fatalf("old environment configuration no longer overrides the saved choice: %q %t %v", path, configured, err)
	}
}
