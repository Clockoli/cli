//go:build !windows

package ai

import "os"

func openClockoliSource(path string) (*os.File, error) { return os.Open(path) }
func clockoliChangeClock(_ *os.File, info os.FileInfo) (string, bool) {
	return clockoliJSONLChangeTime(info)
}
