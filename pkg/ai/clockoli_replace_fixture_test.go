package ai

import (
	"os"
	"runtime"
)

// MoveFileEx cannot overwrite an open destination on Windows. The same
// pinned handle can be detached, then a distinct file placed at the path.
func replacePinnedFixture(from, to string) error {
	if runtime.GOOS == "windows" {
		if e := os.Rename(to, to+".previous"); e != nil {
			return e
		}
	}
	return os.Rename(from, to)
}
