//go:build !windows

package ai

import (
	"os"
	"syscall"
)

// A native filename must not be a hard-link alias for another collector.
func singleGenericLink(_ string, info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}
