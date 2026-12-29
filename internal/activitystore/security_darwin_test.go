//go:build darwin

package activitystore

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func addTestACL(t *testing.T, path string) {
	t.Helper()
	out, err := exec.Command("chmod", "+a", "everyone allow read", path).CombinedOutput()
	if err != nil {
		t.Fatalf("add synthetic ACL: %v: %s", err, out)
	}
}

func TestDarwinExistingStorageRejectsACLWithoutMutation(t *testing.T) {
	for _, target := range []string{"config", "key", "db", "db-parent", "-wal", "-shm", "-journal"} {
		t.Run(target, func(t *testing.T) {
			root := t.TempDir()
			o := Options{ConfigDir: filepath.Join(root, "config"), DBPath: filepath.Join(root, "data", "activity.sqlite")}
			s, err := Open(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			path := map[string]string{"config": o.ConfigDir, "key": filepath.Join(o.ConfigDir, "identity.key"), "db": o.DBPath, "db-parent": filepath.Dir(o.DBPath)}[target]
			if path == "" {
				path = o.DBPath + target
				if err := os.WriteFile(path, []byte("sidecar sentinel"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			keyBefore, err := os.ReadFile(filepath.Join(o.ConfigDir, "identity.key"))
			if err != nil {
				t.Fatal(err)
			}
			dbBefore, err := os.ReadFile(o.DBPath)
			if err != nil {
				t.Fatal(err)
			}
			var sidecarBefore []byte
			if path == o.DBPath+"-wal" || path == o.DBPath+"-shm" || path == o.DBPath+"-journal" {
				sidecarBefore, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			}
			addTestACL(t, path)
			if err := noDarwinACL(path); err == nil {
				t.Fatal("native ACL query did not detect synthetic ACE")
			}
			for _, open := range []struct {
				name string
				fn   func(context.Context, Options) (*Store, error)
			}{{"Open", Open}, {"OpenExisting", OpenExisting}, {"OpenExistingWritable", OpenExistingWritable}} {
				store, err := open.fn(context.Background(), o)
				if store != nil {
					store.Close()
				}
				if err == nil || err == ErrUninitialized {
					t.Fatalf("%s accepted ACL on %s: %v", open.name, target, err)
				}
			}
			keyAfter, err := os.ReadFile(filepath.Join(o.ConfigDir, "identity.key"))
			if err != nil || !bytes.Equal(keyBefore, keyAfter) {
				t.Fatalf("key changed: %v", err)
			}
			dbAfter, err := os.ReadFile(o.DBPath)
			if err != nil || !bytes.Equal(dbBefore, dbAfter) {
				t.Fatalf("database changed: %v", err)
			}
			if sidecarBefore != nil {
				sidecarAfter, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(sidecarBefore, sidecarAfter) {
					t.Fatalf("sidecar changed: %v", err)
				}
			}
			if err := noDarwinACL(path); err == nil {
				t.Fatal("ACL was removed")
			}
			if path != o.ConfigDir && path != filepath.Dir(o.DBPath) {
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatalf("target mode changed: %v %v", info, err)
				}
			}
		})
	}
}

func TestDarwinNewStorageRejectsInheritableParentACL(t *testing.T) {
	for _, target := range []string{"config", "db-parent"} {
		t.Run(target, func(t *testing.T) {
			root := t.TempDir()
			config := filepath.Join(root, "config")
			parent := filepath.Join(root, "data")
			for _, dir := range []string{config, parent} {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			aclTarget := parent
			if target == "config" {
				aclTarget = config
			}
			// An inheritable ACE can silently grant access to future files.
			out, err := exec.Command("chmod", "+a", "everyone allow read,file_inherit,directory_inherit", aclTarget).CombinedOutput()
			if err != nil {
				t.Fatalf("add inheritable ACL: %v: %s", err, out)
			}
			o := Options{ConfigDir: config, DBPath: filepath.Join(parent, "activity.sqlite")}
			if s, err := Open(context.Background(), o); err == nil {
				s.Close()
				t.Fatal("accepted inheritable directory ACL")
			}
			for _, path := range []string{filepath.Join(config, "identity.key"), o.DBPath} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("created private storage despite unsafe parent: %s: %v", path, err)
				}
			}
		})
	}
}

func TestDarwinNoACLDefaultStorage(t *testing.T) {
	o := Options{ConfigDir: filepath.Join(t.TempDir(), "config")}
	s, err := Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenExisting(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
}
