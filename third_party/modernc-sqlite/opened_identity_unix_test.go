//go:build (darwin || linux) && (amd64 || arm64)

package sqlite_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"modernc.org/libc"
	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func pathIdentity(path string) (sqlite.FileIdentity, error) {
	s, e := os.Stat(path)
	if e != nil {
		return sqlite.FileIdentity{}, e
	}
	x := s.Sys().(*syscall.Stat_t)
	return sqlite.FileIdentity{Device: uint64(x.Dev), File: uint64(x.Ino)}, nil
}

func TestRejectNonLockingDefaultVFS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.db")
	seed(t, path)
	tls := libc.NewTLS()
	defer tls.Close()
	original := sqlite3.Xsqlite3_vfs_find(tls, 0)
	name, err := libc.CString("unix-none")
	if err != nil {
		t.Fatal(err)
	}
	defer libc.Xfree(tls, name)
	unsafeVFS := sqlite3.Xsqlite3_vfs_find(tls, name)
	if unsafeVFS == 0 || original == 0 {
		t.Skip("built-in Unix VFS aliases unavailable")
	}
	if rc := sqlite3.Xsqlite3_vfs_register(tls, unsafeVFS, 1); rc != sqlite3.SQLITE_OK {
		t.Fatalf("register non-locking VFS: %d", rc)
	}
	defer func() {
		if rc := sqlite3.Xsqlite3_vfs_register(tls, original, 1); rc != sqlite3.SQLITE_OK {
			t.Errorf("restore default VFS: %d", rc)
		}
	}()
	d := db(t, path)
	c, err := d.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = c.Raw(func(driverConn any) error {
		_, identityErr := driverConn.(sqlite.OpenedMainFileIdentity).FileControlMainFileIdentity()
		return identityErr
	})
	if !errors.Is(err, sqlite.ErrUnsupportedMainFile) {
		t.Fatal("accepted non-locking VFS as the trusted default")
	}
}
