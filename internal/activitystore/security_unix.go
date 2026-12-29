//go:build !windows && !darwin

package activitystore

import (
	"errors"
	"os"
)

func makePrivateDir(path string) error { return os.MkdirAll(path, 0700) }
func createPrivateFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
}
func checkDirectory(path string, private bool) error {
	if !private {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0700 {
		return errors.New("unsafe directory mode")
	}
	return nil
}
func checkPrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return errors.New("unsafe file mode")
	}
	return nil
}

func checkPrivateSidecar(path string) error { return checkPrivateFile(path) }
