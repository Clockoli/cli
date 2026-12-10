//go:build darwin

package ai

import (
	"os"
	"strconv"
	"syscall"
)

func clockoliJSONLChangeTime(info os.FileInfo) (string, bool) {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	return strconv.FormatInt(s.Ctimespec.Sec, 10) + ":" + strconv.FormatInt(s.Ctimespec.Nsec, 10), true
}
