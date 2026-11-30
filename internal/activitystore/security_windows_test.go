//go:build windows

package activitystore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func assertStoragePrivate(t *testing.T, o Options) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{o.ConfigDir, filepath.Dir(o.DBPath), filepath.Join(o.ConfigDir, "identity.key"), o.DBPath} {
		if err := checkPrivateACL(path); err != nil {
			t.Fatalf("storage ACL invalid: %v", err)
		}
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil || sd == nil {
			t.Fatalf("security descriptor unavailable: %v", err)
		}
		owner, _, err := sd.Owner()
		if err != nil || owner == nil || !owner.Equals(user.User.Sid) {
			t.Fatal("storage is not owned by token user")
		}
		control, _, err := sd.Control()
		if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
			t.Fatal("storage ACL inherits from parent")
		}
	}
}
func setTestACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}
func assertUnsafeDatabaseRejected(t *testing.T, ctx context.Context, o Options) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	setTestACL(t, o.DBPath, "D:P(A;;FA;;;"+user.User.Sid.String()+")(A;;FR;;;WD)")
	if s, err := OpenExisting(ctx, o); err == nil {
		s.Close()
		t.Fatal("world-readable database accepted")
	}
	if err := checkPrivateACL(o.DBPath); err == nil {
		t.Fatal("read repaired unsafe ACL")
	}
}
func TestWindowsPrivateACLRejectsForeignDirectoryEntry(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "private")
	if err := makePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	setTestACL(t, dir, "D:P(A;OICI;FA;;;"+user.User.Sid.String()+")(A;OICI;FR;;;WD)")
	db := filepath.Join(dir, "activity.sqlite")
	if s, err := Open(context.Background(), Options{ConfigDir: dir, DBPath: db}); err == nil {
		s.Close()
		t.Fatal("unsafe directory accepted")
	}
	if _, err := os.Lstat(filepath.Join(dir, "identity.key")); !os.IsNotExist(err) {
		t.Fatal("key created in unsafe directory")
	}
	if err := checkPrivateACL(dir); err == nil {
		t.Fatal("directory ACL repaired")
	}
}
func TestWindowsExistingUnsafeFilesUntouched(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "private")
	if err := makePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "identity.key")
	if err := os.WriteFile(key, []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	setTestACL(t, key, "D:P(A;;FA;;;"+user.User.Sid.String()+")(A;;FR;;;WD)")
	if s, err := Open(context.Background(), Options{ConfigDir: dir}); err == nil {
		s.Close()
		t.Fatal("unsafe key accepted")
	}
	b, err := os.ReadFile(key)
	if err != nil || string(b) != "sentinel" {
		t.Fatal("unsafe key changed")
	}
	if err := checkPrivateACL(key); err == nil {
		t.Fatal("unsafe key ACL repaired")
	}
	if _, err := os.Lstat(filepath.Join(dir, "activity.sqlite")); !os.IsNotExist(err) {
		t.Fatal("database created with unsafe key")
	}
}

func TestWindowsExistingUnsafeDatabaseDoesNotCreateKey(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "private")
	if err := makePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "activity.sqlite")
	if err := os.WriteFile(db, []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	setTestACL(t, db, "D:P(A;;FA;;;"+user.User.Sid.String()+")(A;;FR;;;WD)")
	if s, err := Open(context.Background(), Options{ConfigDir: dir, DBPath: db}); err == nil {
		s.Close()
		t.Fatal("unsafe database accepted")
	}
	if _, err := os.Lstat(filepath.Join(dir, "identity.key")); !os.IsNotExist(err) {
		t.Fatal("key created before rejecting database")
	}
	b, err := os.ReadFile(db)
	if err != nil || string(b) != "sentinel" {
		t.Fatal("unsafe database changed")
	}
	if err := checkPrivateACL(db); err == nil {
		t.Fatal("unsafe database ACL repaired")
	}
}

func TestWindowsSharedDBParentRejectedWithoutRepair(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "private")
	if err := makePrivateDir(config); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(root, "shared")
	if err := os.Mkdir(shared, 0755); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	setTestACL(t, shared, "D:P(A;OICI;FA;;;"+user.User.Sid.String()+")(A;OICI;FR;;;WD)")
	db := filepath.Join(shared, "activity.sqlite")
	if s, err := Open(context.Background(), Options{ConfigDir: config, DBPath: db}); err == nil {
		s.Close()
		t.Fatal("shared DB parent accepted")
	}
	if _, err := os.Lstat(db); !os.IsNotExist(err) {
		t.Fatal("database created in shared parent")
	}
	if _, err := os.Lstat(filepath.Join(config, "identity.key")); !os.IsNotExist(err) {
		t.Fatal("key created before rejecting DB parent")
	}
	if err := checkPrivateACL(shared); err == nil {
		t.Fatal("shared parent repaired")
	}
}

func TestWindowsDBParentRequiresOwnerFileInheritance(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config")
	parent := filepath.Join(root, "db")
	if err := makePrivateDir(config); err != nil {
		t.Fatal(err)
	}
	if err := makePrivateDir(parent); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	setTestACL(t, parent, "D:P(A;;FA;;;"+user.User.Sid.String()+")(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if s, err := Open(context.Background(), Options{ConfigDir: config, DBPath: filepath.Join(parent, "activity.sqlite")}); err == nil {
		s.Close()
		t.Fatal("database parent without owner file inheritance accepted")
	}
	if _, err := os.Lstat(filepath.Join(config, "identity.key")); !os.IsNotExist(err) {
		t.Fatalf("key created: %v", err)
	}
}

func TestWindowsSidecarACLRejectsForeignAccessBeforeKeyCreation(t *testing.T) {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		t.Run(suffix, func(t *testing.T) {
			root := t.TempDir()
			config := filepath.Join(root, "config")
			parent := filepath.Join(root, "db")
			if err := makePrivateDir(config); err != nil {
				t.Fatal(err)
			}
			if err := makePrivateDir(parent); err != nil {
				t.Fatal(err)
			}
			user, err := windows.GetCurrentProcessToken().GetTokenUser()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(parent, "activity.sqlite")
			if err := os.WriteFile(path+suffix, []byte("sentinel"), 0600); err != nil {
				t.Fatal(err)
			}
			setTestACL(t, path+suffix, "D:P(A;;FA;;;"+user.User.Sid.String()+")(A;;FR;;;WD)")
			for _, open := range []func(context.Context, Options) (*Store, error){Open, OpenExisting, OpenExistingWritable} {
				if s, err := open(context.Background(), Options{ConfigDir: config, DBPath: path}); err == nil {
					s.Close()
					t.Fatal("foreign-readable sidecar accepted")
				} else if errors.Is(err, ErrUninitialized) {
					t.Fatal("sidecar was not rejected before missing key/database")
				}
			}
			if _, err := os.Lstat(filepath.Join(config, "identity.key")); !os.IsNotExist(err) {
				t.Fatalf("key created: %v", err)
			}
		})
	}
}

func TestWindowsSQLiteWALSidecarsRemainPrivate(t *testing.T) {
	s, o, _ := fixture(t)
	if _, err := s.db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS sidecar_probe (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		path := o.DBPath + suffix
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("missing SQLite sidecar %s: %v", suffix, err)
		}
		if err := checkPrivateSidecar(path); err != nil {
			t.Fatalf("SQLite sidecar %s unsafe: %v", suffix, err)
		}
	}
	reader, err := OpenExisting(context.Background(), o)
	if err != nil {
		t.Fatalf("read existing WAL: %v", err)
	}
	reader.Close()
}

func TestWindowsNonFileSidecarRejectedBeforeKeyCreation(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config")
	parent := filepath.Join(root, "db")
	if err := makePrivateDir(config); err != nil {
		t.Fatal(err)
	}
	if err := makePrivateDir(parent); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "activity.sqlite")
	if err := makePrivateDir(path + "-journal"); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(context.Background(), Options{ConfigDir: config, DBPath: path}); err == nil {
		s.Close()
		t.Fatal("directory sidecar accepted")
	}
	if _, err := os.Lstat(filepath.Join(config, "identity.key")); !os.IsNotExist(err) {
		t.Fatalf("key created: %v", err)
	}
}

func TestWindowsSQLiteURIUsesDrivePathNotAuthority(t *testing.T) {
	u := sqliteFileURI(`C:\clockoli data\activity.sqlite`)
	if u.Host != "" || u.Path != "/C:/clockoli data/activity.sqlite" || u.String() != "file:///C:/clockoli%20data/activity.sqlite" {
		t.Fatal("SQLite URI interpreted the Windows drive as a network authority")
	}
}
