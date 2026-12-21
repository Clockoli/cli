//go:build windows

package privatefs

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func privateAttributes(directory bool) (*windows.SecurityAttributes, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sid := user.User.Sid.String()
	flags := ""
	if directory {
		flags = "OICI"
	}
	// Explicit owner is important for elevated tokens whose default owner is BA.
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;" + flags + ";FA;;;" + sid + ")(A;" + flags + ";FA;;;SY)(A;" + flags + ";FA;;;BA)")
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

func MkdirAll(path string, mode os.FileMode) error {
	if _, err := os.Lstat(path); err == nil {
		return nil // Existing directories are only checked, never changed.
	} else if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(path)
	if parent != path {
		if err := MkdirAll(parent, mode); err != nil {
			return err
		}
	}
	if err := Mkdir(path, mode); err != nil && !os.IsExist(err) {
		return err
	}
	return nil
}

func Mkdir(path string, mode os.FileMode) error {
	if mode != 0700 {
		return errors.New("expected private directory")
	}
	sa, err := privateAttributes(true)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err = windows.CreateDirectory(p, sa); err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

func CreateFile(path string) (*os.File, error) {
	sa, err := privateAttributes(false)
	if err != nil {
		return nil, err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func Check(path string, directory bool, sidecar bool) error {
	info, e := os.Lstat(path)
	if e != nil || info.IsDir() != directory || !directory && !info.Mode().IsRegular() {
		return errors.New("unsafe file type")
	}
	return checkACL(path, directory, sidecar)
}

// Verify every inherited object to a protected anchor. A private parent
// alone cannot prove that an existing child lacks explicit foreign grants.
func tree(path string, directory bool) error {
	for {
		info, err := os.Lstat(path)
		if err != nil || info.IsDir() != directory || !directory && !info.Mode().IsRegular() {
			return errors.New("invalid private path")
		}
		if checkACL(path, directory, false) == nil {
			return nil
		}
		if err = checkACL(path, directory, true); err != nil {
			return err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return errors.New("no protected ancestor")
		}
		path, directory = parent, true
	}
}

func CheckDirectory(path string) error { return tree(path, true) }
func Perm(path string, info os.FileInfo) os.FileMode {
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(current, info) || tree(path, info.IsDir()) != nil {
		return 0777
	}
	if info.IsDir() {
		return 0700
	}
	return 0600
}

func checkACL(path string, directory, sidecar bool) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	owner := user.User.Sid
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		return errors.New("unavailable security descriptor")
	}
	actual, _, err := sd.Owner()
	if err != nil || actual == nil || (!actual.Equals(owner) && !(sidecar && actual.Equals(admins))) {
		return errors.New("foreign owner")
	}
	control, _, err := sd.Control()
	if err != nil || (!sidecar && control&windows.SE_DACL_PROTECTED == 0) {
		return errors.New("inherited ACL")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return errors.New("missing ACL")
	}
	type aclHeader struct {
		Revision, Reserved     byte
		Size, Count, Reserved2 uint16
	}
	count := (*aclHeader)(unsafe.Pointer(acl)).Count
	if count == 0 {
		return errors.New("empty ACL")
	}
	userAccess := false
	ownerInheritance := false
	for i := uint16(0); i < count; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(i), &ace); err != nil || ace == nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || (!sidecar && ace.Header.AceFlags&windows.INHERITED_ACE != 0) {
			return errors.New("unrecognized ACL entry")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(owner) && !sid.Equals(system) && !sid.Equals(admins) {
			return errors.New("foreign ACL entry")
		}
		// Full access is required for SQLite writes and for key maintenance.
		if sid.Equals(owner) && ace.Header.AceFlags&windows.INHERIT_ONLY_ACE == 0 && (ace.Mask&windows.GENERIC_ALL != 0 || ace.Mask&0x1f01ff == 0x1f01ff) {
			userAccess = true
		}
		if sid.Equals(owner) && ace.Header.AceFlags&windows.OBJECT_INHERIT_ACE != 0 && ace.Header.AceFlags&windows.INHERIT_ONLY_ACE == 0 && (ace.Mask&windows.GENERIC_ALL != 0 || ace.Mask&0x1f01ff == 0x1f01ff) {
			ownerInheritance = true
		}
	}
	if !userAccess || (directory && !ownerInheritance) {
		return errors.New("missing owner access")
	}
	return nil
}

// Windows has no portable fsync for a read-only directory handle.
// Flush data on writable files before close and use write-through moves.
func SyncDirectory(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("expected directory")
	}
	return nil
}
func Replace(from, to string) error {
	a, e := windows.UTF16PtrFromString(from)
	if e != nil {
		return e
	}
	b, e := windows.UTF16PtrFromString(to)
	if e != nil {
		return e
	}
	return windows.MoveFileEx(a, b, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
