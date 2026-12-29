// Copyright 2026 Clockoli contributors. All rights reserved.
// Use of this source code is governed by a BSD-style license in LICENSE.
//go:build windows && (amd64 || arm64)

package sqlite

import (
	"golang.org/x/sys/windows"
	sqlite3 "modernc.org/sqlite/lib"
	"unsafe"
)

const trustedMainVFSName = "win32"

func openedFileIdentity(c *conn, _ uintptr) (FileIdentity, error) {
	p := c.tls.Alloc(int(unsafe.Sizeof(uintptr(0))))
	defer c.tls.Free(int(unsafe.Sizeof(uintptr(0))))
	*(*uintptr)(unsafe.Pointer(p)) = 0
	if e := c.fileControl("main", sqlite3.SQLITE_FCNTL_WIN32_GET_HANDLE, p); e != nil {
		return FileIdentity{}, e
	}
	h := *(*uintptr)(unsafe.Pointer(p))
	if h == 0 || h == ^uintptr(0) {
		return FileIdentity{}, ErrUnsupportedMainFile
	}
	var info windows.ByHandleFileInformation
	if e := windows.GetFileInformationByHandle(windows.Handle(h), &info); e != nil {
		return FileIdentity{}, e
	}
	return FileIdentity{Device: uint64(info.VolumeSerialNumber), File: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)}, nil
}
