// Copyright 2024 The Sqlite Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package sqlite // import "modernc.org/sqlite"

import (
	"errors"
	"unsafe"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

// Access to sqlite3_file_control
// FileIdentity identifies the physical main database file on one filesystem.
// Device is Unix st_dev or Windows volume serial; File is Unix st_ino or
// Windows 64-bit file index. These are not content hashes or persistent UUIDs.
type FileIdentity struct {
	Device uint64
	File   uint64
}

// OpenedMainFileIdentity is implemented by this fork's driver connection.
// Use inside (*sql.Conn).Raw, on a pinned connection. No path lookup occurs.
type OpenedMainFileIdentity interface {
	FileControlMainFileIdentity() (FileIdentity, error)
}

var ErrUnsupportedMainFile = errors.New("sqlite: main database is not an opened file on the default VFS")

var _ OpenedMainFileIdentity = (*conn)(nil)

// Pin the built-in locking VFS at driver initialization. Comparing against
// the current default would trust a subsequently registered non-locking VFS.
var trustedMainVFS = func() uintptr {
	if trustedMainVFSName == "" {
		return 0
	}
	tls := libc.NewTLS()
	defer tls.Close()
	name, err := libc.CString(trustedMainVFSName)
	if err != nil {
		return 0
	}
	defer libc.Xfree(tls, name)
	return sqlite3.Xsqlite3_vfs_find(tls, name)
}()

func (c *conn) FileControlMainFileIdentity() (FileIdentity, error) {
	var zero FileIdentity
	size := int(unsafe.Sizeof(uintptr(0)))
	p := c.tls.Alloc(size)
	defer c.tls.Free(size)
	*(*uintptr)(unsafe.Pointer(p)) = 0
	if err := c.fileControl("main", sqlite3.SQLITE_FCNTL_FILE_POINTER, p); err != nil {
		return zero, err
	}
	file := *(*uintptr)(unsafe.Pointer(p))
	if file == 0 {
		return zero, ErrUnsupportedMainFile
	}
	*(*uintptr)(unsafe.Pointer(p)) = 0
	if err := c.fileControl("main", sqlite3.SQLITE_FCNTL_VFS_POINTER, p); err != nil {
		return zero, err
	}
	if trustedMainVFS == 0 || *(*uintptr)(unsafe.Pointer(p)) != trustedMainVFS {
		return zero, ErrUnsupportedMainFile
	}
	return openedFileIdentity(c, file)
}

// Access to sqlite3_file_control
type FileControl interface {
	// Set or query SQLITE_FCNTL_PERSIST_WAL, returns set mode or query result
	FileControlPersistWAL(dbName string, mode int) (int, error)
	// Query SQLITE_FCNTL_DATA_VERSION, returns the pager-cache data version
	// for dbName. The value changes whenever the contents of the database
	// file change, which makes it suitable for cache-invalidation use cases.
	// See
	// https://www.sqlite.org/c3ref/c_fcntl_begin_atomic_write.html#sqlitefcntldataversion.
	FileControlDataVersion(dbName string) (uint32, error)
}

var _ FileControl = (*conn)(nil)

func (c *conn) FileControlPersistWAL(dbName string, mode int) (int, error) {
	pi32 := c.tls.Alloc(4)
	defer c.tls.Free(4)

	*(*int32)(unsafe.Pointer(pi32)) = int32(mode)
	err := c.fileControl(dbName, sqlite3.SQLITE_FCNTL_PERSIST_WAL, pi32)
	return int(*(*int32)(unsafe.Pointer(pi32))), err
}

func (c *conn) FileControlDataVersion(dbName string) (uint32, error) {
	pu32 := c.tls.Alloc(4)
	defer c.tls.Free(4)

	*(*uint32)(unsafe.Pointer(pu32)) = 0
	err := c.fileControl(dbName, sqlite3.SQLITE_FCNTL_DATA_VERSION, pu32)
	return *(*uint32)(unsafe.Pointer(pu32)), err
}

func (c *conn) fileControl(dbName string, op int, pArg uintptr) error {
	zDbName, err := libc.CString(dbName)
	if err != nil {
		return err
	}
	defer c.free(zDbName)

	if rc := sqlite3.Xsqlite3_file_control(c.tls, c.db, zDbName, int32(op), pArg); rc != sqlite3.SQLITE_OK {
		return c.errstr(rc)
	}

	return nil
}
