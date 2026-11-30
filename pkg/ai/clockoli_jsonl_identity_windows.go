//go:build windows

package ai

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// Identify the open handle, not the path: a rename can replace that path
// without changing the file being read. The volume and file index survive
// appends but differ after an atomic replacement with identical contents.
func clockoliJSONLFileID(fh *os.File, _ os.FileInfo) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(fh.Fd()), &info); err != nil {
		return "", err
	}
	index := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	return fmt.Sprintf("%d:%d", info.VolumeSerialNumber, index), nil
}
