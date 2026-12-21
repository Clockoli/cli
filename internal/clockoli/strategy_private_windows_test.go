//go:build windows

package clockoli

import (
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/privatefs"
)

func TestStrategyPrivateDirectoryUsesWindowsACL(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := privatefs.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if !privateDirectory(dir) {
		t.Fatal("private ACL directory rejected")
	}
}
