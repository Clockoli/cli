//go:build !windows

package processlock

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func checkTargetLinks(path string) error {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil // A new file uses the resolved parent + basename identity.
	}
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("failed checking lock target")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return errors.New("lock target has multiple links or unknown identity")
	}
	return nil
}

func ensureLockRoot(root string) error {
	parent := filepath.Dir(root)
	for _, path := range []string{parent, root} {
		if err := os.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
			return errors.New("failed creating private lock directory")
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe lock directory")
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uint32(os.Getuid()) || info.Mode().Perm()&0o022 != 0 {
			return errors.New("unsafe lock directory ownership or permissions")
		}
		if path == root && info.Mode().Perm()&0o077 != 0 {
			return errors.New("lock directory is not private")
		}
	}
	return nil
}
