package ai

import (
	"encoding/binary"
	"os"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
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
	// Two writes in one system tick can share ChangeTime, even on NTFS.
	// Do not issue a reusable proof while this tick can still be assigned
	// to a subsequent write. An old file needs no wait. Fail closed on
	// clock skew or a writer that keeps changing the handle.
	var now windows.Filetime
	windows.GetSystemTimeAsFileTime(&now)
	for attempts := 0; int64(now.HighDateTime)<<32|int64(now.LowDateTime) <= basic.Changed; attempts++ {
		if attempts == 32 {
			return "", false
		}
		time.Sleep(time.Millisecond)
		windows.GetSystemTimeAsFileTime(&now)
	}
	stamp := "tick2:" + strconv.FormatInt(basic.Changed, 10)
	// Bind the per-file update sequence number too where a change journal
	// is available. Reading this file control never creates a journal.
	var record [1024]byte
	var n uint32
	if windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_READ_FILE_USN_DATA, nil, 0, &record[0], uint32(len(record)), &n, nil) == nil {
		if n < 32 || binary.LittleEndian.Uint32(record[:4]) != n {
			return "", false
		}
		at := 24 // USN_RECORD_V2, two 64-bit file references
		switch binary.LittleEndian.Uint16(record[4:6]) {
		case 2:
		case 3:
			at = 40 // USN_RECORD_V3, two 128-bit file references
		default:
			return "", false
		}
		if n < uint32(at+8) {
			return "", false
		}
		stamp += ":" + strconv.FormatUint(binary.LittleEndian.Uint64(record[at:at+8]), 10)
	}
	return stamp, true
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
