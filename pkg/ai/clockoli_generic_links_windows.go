package ai

import (
	"os"

	"golang.org/x/sys/windows"
)

func singleGenericLink(path string, _ os.FileInfo) bool {
	f, e := os.Open(path)
	if e != nil {
		return false
	}
	defer f.Close()
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info) == nil && info.NumberOfLinks == 1
}
