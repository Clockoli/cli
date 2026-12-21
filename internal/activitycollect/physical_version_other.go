//go:build !darwin && !linux && !windows

package activitycollect

// PhysicalFileVersion is unavailable without a dependable change counter.
// Callers requiring a bounded physical identity must fail closed.
func PhysicalFileVersion(string) (string, bool) { return "", false }
