//go:build linux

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
	return strconv.FormatInt(s.Ctim.Sec, 10) + ":" + strconv.FormatInt(s.Ctim.Nsec, 10), true
}
