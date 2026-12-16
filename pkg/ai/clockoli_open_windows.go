package ai

import (
	"golang.org/x/sys/windows"
	"os"
	"strconv"
	"unsafe"
)

// Keep the old object pinned without denying an agent atomic replacement.
// Callers always compare the final pathname with the retained handle.
func openClockoliSource(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// os.FileInfo on Windows exposes creation and write times but omits
// FILE_BASIC_INFO.ChangeTime. A restored last-write time is not a proof.
func clockoliChangeClock(f *os.File, _ os.FileInfo) (string, bool) {
	var basic struct {
		Created, Accessed, Written, Changed int64
		Attributes, Reserved                uint32
	}
	err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
	if err != nil || basic.Changed <= 0 {
		return "", false
	}
	return strconv.FormatInt(basic.Changed, 10), true
}

// ClockoliWindowsFileVersion uses the same identity and change stamp as
// authenticated JSONL cursors, including the path-to-handle comparison.
func ClockoliWindowsFileVersion(path string) (string, bool) {
	before, e := os.Lstat(path)
	if e != nil || !before.Mode().IsRegular() {
		return "", false
	}
	f, e := openClockoliSource(path)
	if e != nil {
		return "", false
	}
	defer f.Close()
	v, e := clockoliVerificationVersion(f, path, before)
	return v, e == nil
}
