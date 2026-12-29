//go:build darwin || linux || freebsd || openbsd || netbsd || dragonfly

package attributionparity

import (
	"runtime"
	"syscall"
)

func peakRSSBytes() int64 {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return 0
	}
	rss := int64(usage.Maxrss)
	if runtime.GOOS == "linux" {
		rss *= 1024
	}
	return rss
}
