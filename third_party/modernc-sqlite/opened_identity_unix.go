// Copyright 2026 Clockoli contributors. All rights reserved.
// Use of this source code is governed by a BSD-style license in LICENSE.
//go:build (darwin || linux) && (amd64 || arm64)

package sqlite

import (
	sqlite3 "modernc.org/sqlite/lib"
	"syscall"
	"unsafe"
)

const trustedMainVFSName = "unix"

func openedFileIdentity(_ *conn, p uintptr) (FileIdentity, error) {
	f := (*sqlite3.TunixFile)(unsafe.Pointer(p))
	if f.FpMethod == 0 || f.Fh < 0 {
		return FileIdentity{}, ErrUnsupportedMainFile
	}
	var s syscall.Stat_t
	if e := syscall.Fstat(int(f.Fh), &s); e != nil {
		return FileIdentity{}, e
	}
	return FileIdentity{Device: uint64(s.Dev), File: uint64(s.Ino)}, nil
}
