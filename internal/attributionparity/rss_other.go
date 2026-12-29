//go:build !darwin && !linux && !freebsd && !openbsd && !netbsd && !dragonfly

package attributionparity

// Optional diagnostic only; these targets do not expose the Unix rusage API.
func peakRSSBytes() int64 { return 0 }
