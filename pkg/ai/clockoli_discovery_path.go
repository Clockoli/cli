package ai

import (
	"os"
	"path/filepath"
)

// aiDiscoveryPathAbsent distinguishes a missing optional source from a path
// whose existing component is a file, broken link, or inaccessible directory.
// Windows can report os.ErrNotExist for an os.Stat beneath a regular file.
func aiDiscoveryPathAbsent(path string) bool {
	original := path
	for {
		info, err := os.Stat(path)
		if err == nil {
			return path != original && info.IsDir()
		}
		if !os.IsNotExist(err) {
			return false
		}
		// A dangling symlink is not an absent optional source.
		if _, err := os.Lstat(path); err == nil || !os.IsNotExist(err) {
			return false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}
