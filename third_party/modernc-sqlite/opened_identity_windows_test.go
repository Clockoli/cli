//go:build windows && (amd64 || arm64)

package sqlite_test

import (
	"golang.org/x/sys/windows"
	sqlite "modernc.org/sqlite"
	"os"
)

func pathIdentity(path string) (sqlite.FileIdentity, error) {
	f, e := os.Open(path)
	if e != nil {
		return sqlite.FileIdentity{}, e
	}
	defer f.Close()
	var x windows.ByHandleFileInformation
	e = windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &x)
	return sqlite.FileIdentity{Device: uint64(x.VolumeSerialNumber), File: uint64(x.FileIndexHigh)<<32 | uint64(x.FileIndexLow)}, e
}
