//go:build !windows

package activitystore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func assertStoragePrivate(t *testing.T, o Options) {
	t.Helper()
	for _, p := range []string{o.ConfigDir, filepath.Join(o.ConfigDir, "identity.key"), o.DBPath} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0600)
		if p == o.ConfigDir {
			want = 0700
		}
		if info.Mode().Perm() != want {
			t.Fatalf("unsafe mode: %v", info.Mode())
		}
	}
}
func assertUnsafeDatabaseRejected(t *testing.T, ctx context.Context, o Options) {
	t.Helper()
	if err := os.Chmod(o.DBPath, 0644); err != nil {
		t.Fatal(err)
	}
	if s, err := OpenExisting(ctx, o); err == nil {
		s.Close()
		t.Fatal("unsafe database permissions accepted")
	}
	info, err := os.Stat(o.DBPath)
	if err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("read changed permissions: %v %v", info, err)
	}
}

func TestExistingDBParentPermissionsUnchanged(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "shared")
	if err := os.Mkdir(parent, 0755); err != nil {
		t.Fatal(err)
	}
	// A restrictive umask can turn the requested 0755 into 0700. Set up
	// a genuinely shared parent before checking that Open leaves it alone.
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), Options{ConfigDir: filepath.Join(dir, "private"), DBPath: filepath.Join(parent, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0755 {
		t.Fatalf("changed caller's directory permissions: %v", info.Mode().Perm())
	}
}

func TestExistingConfigDirectoryPermissionsAreNotChanged(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), Options{ConfigDir: parent, DBPath: filepath.Join(parent, "activity.sqlite")})
	if s != nil {
		s.Close()
	}
	if err == nil {
		t.Fatal("accepted a non-private identity directory")
	}
	info, statErr := os.Stat(parent)
	if statErr != nil || info.Mode().Perm() != 0755 {
		t.Fatalf("changed caller-owned directory permissions: %v", statErr)
	}
	if _, statErr = os.Stat(filepath.Join(parent, "activity.sqlite")); !os.IsNotExist(statErr) {
		t.Fatal("created database despite an unsafe identity directory")
	}
}

func TestUnsafeExistingSidecarsRejectedBeforeKeyCreation(t *testing.T) {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		for _, kind := range []string{"mode", "symlink"} {
			t.Run(suffix+kind, func(t *testing.T) {
				root := t.TempDir()
				o := Options{ConfigDir: filepath.Join(root, "config"), DBPath: filepath.Join(root, "db", "activity.sqlite")}
				if err := os.MkdirAll(o.ConfigDir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(o.DBPath), 0700); err != nil {
					t.Fatal(err)
				}
				sidecar := o.DBPath + suffix
				if kind == "symlink" {
					if err := os.Symlink(filepath.Join(root, "missing"), sidecar); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(sidecar, []byte("sentinel"), 0644); err != nil {
					t.Fatal(err)
				} else if err := os.Chmod(sidecar, 0644); err != nil {
					t.Fatal(err)
				}
				for _, open := range []struct {
					name string
					fn   func(context.Context, Options) (*Store, error)
				}{
					{"Open", Open}, {"OpenExisting", OpenExisting}, {"OpenExistingWritable", OpenExistingWritable},
				} {
					store, err := open.fn(context.Background(), o)
					if store != nil {
						store.Close()
					}
					if err == nil || (open.name != "Open" && errors.Is(err, ErrUninitialized)) {
						t.Fatalf("%s accepted unsafe sidecar: %v", open.name, err)
					}
				}
				if _, err := os.Lstat(filepath.Join(o.ConfigDir, "identity.key")); !os.IsNotExist(err) {
					t.Fatalf("key created: %v", err)
				}
				if _, err := os.Lstat(o.DBPath); !os.IsNotExist(err) {
					t.Fatalf("database created: %v", err)
				}
			})
		}
	}
}
