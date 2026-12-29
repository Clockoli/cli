package activitystore

import (
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
)

func makePrivateDir(path string) error                { return privatefs.MkdirAll(path, 0700) }
func createPrivateFile(path string) (*os.File, error) { return privatefs.CreateFile(path) }
func checkDirectory(path string, _ bool) error        { return privatefs.CheckDirectory(path) }
func checkPrivateFile(path string) error              { return privatefs.Check(path, false, false) }
func checkPrivateACL(path string) error {
	i, e := os.Lstat(path)
	if e != nil {
		return e
	}
	return privatefs.Check(path, i.IsDir(), false)
}
func checkPrivateSidecar(path string) error { return privatefs.Check(path, false, true) }
