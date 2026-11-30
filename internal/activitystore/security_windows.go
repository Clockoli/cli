//go:build windows

package activitystore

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

func makePrivateDir(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return nil // Existing directories are only checked, never changed.
	} else if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(path)
	if parent != path {
		if err := makePrivateDir(parent); err != nil {
			return err
		}
	}
	sa, err := privateAttributes(true)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err = windows.CreateDirectory(p, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	return nil
}

func createPrivateFile(path string) (*os.File, error) {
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

// SQLite creates journal/WAL files with inherited security. Therefore its
// parent must itself be private even when the database file has a private ACL.
func checkDirectory(path string, _ bool) error { return checkPrivateACL(path) }

func checkPrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("unsafe file type")
	}
	return checkPrivateACL(path)
}

func checkPrivateACL(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	return checkACL(path, info.IsDir(), false)
}

// SQLite-created sidecars can inherit ACEs and, under elevated tokens, have
// Administrators as their default owner. The parent is checked separately.
func checkPrivateSidecar(path string) error { return checkACL(path, false, true) }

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
