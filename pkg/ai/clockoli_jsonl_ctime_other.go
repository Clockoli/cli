//go:build !darwin && !linux

package ai

import "os"

// Without a trustworthy change counter the optimized path is unavailable;
// callers must use the strict public reader (which hashes the whole prefix).
func clockoliJSONLChangeTime(os.FileInfo) (string, bool) { return "", false }
