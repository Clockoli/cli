// Package testfs supplies native permission fixtures for cross-platform tests.
package testfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/privatefs"
	"golang.org/x/sys/windows"
)

// Private temp ancestry gives test-created children real inheritable ACLs.
// Never change the runner's own temp/profile directories.
func Run(m *testing.M) int {
	parent, err := os.MkdirTemp("", "clockoli-tests-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(parent)
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		panic(err)
	}
	root := filepath.Join(parent, "private")
	if err = privatefs.Mkdir(root, 0700); err != nil {
		panic(err)
	}
	for _, key := range []string{"TMP", "TEMP", "APPDATA", "LOCALAPPDATA", "USERPROFILE", "HOME"} {
		if err = os.Setenv(key, root); err != nil {
			panic(err)
		}
	}
	return m.Run()
}

// chmod has no POSIX confidentiality semantics on Windows. Actually
// grant or revoke world read on the test object, retaining owner access.
func Chmod(path string, mode os.FileMode) error {
	token, e := windows.GetCurrentProcessToken().GetTokenUser()
	if e != nil {
		return e
	}
	info, e := os.Lstat(path)
	if e != nil {
		return e
	}
	flags := ""
	if info.IsDir() {
		flags = "OICI"
	}
	world := ""
	if mode&0077 != 0 {
		world = "(A;;FR;;;WD)"
	}
	sid := token.User.Sid.String()
	sd, e := windows.SecurityDescriptorFromString("D:P(A;" + flags + ";FA;;;" + sid + ")" + world)
	if e != nil {
		return e
	}
	acl, _, e := sd.DACL()
	if e != nil {
		return e
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
