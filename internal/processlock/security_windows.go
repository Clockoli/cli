//go:build windows

package processlock

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func checkTargetLinks(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return errors.New("failed checking lock target")
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return errors.New("failed checking lock target")
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return errors.New("failed checking lock target")
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 || info.NumberOfLinks != 1 {
		return errors.New("lock target has multiple links or unknown identity")
	}
	return nil
}

func ensureLockRoot(root string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return errors.New("failed determining lock directory owner")
	}
	owner := user.User.Sid
	// Create without a permissive inherited ACL; os.Mkdir's mode is not an
	// ACL on Windows. SYSTEM and Administrators retain recovery access.
	// Elevated Windows tokens can default new objects to the Administrators
	// group, even when the current user has a full-access ACE. Pin the owner
	// to the token user so subsequent owner validation accepts our own root.
	sd, err := windows.SecurityDescriptorFromString("O:" + owner.String() + "D:P(A;OICI;FA;;;" + owner.String() + ")(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return errors.New("failed preparing private lock directory")
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return errors.New("failed determining system identity")
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return errors.New("failed determining administrators identity")
	}
	for _, path := range []string{filepath.Dir(root), root} {
		p, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return errors.New("invalid lock directory")
		}
		if err := windows.CreateDirectory(p, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return errors.New("failed creating private lock directory")
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe lock directory")
		}
		descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil || descriptor == nil {
			return errors.New("failed checking lock directory ACL")
		}
		actualOwner, _, err := descriptor.Owner()
		if err != nil || actualOwner == nil || !actualOwner.Equals(owner) {
			return errors.New("foreign lock directory owner")
		}
		control, _, err := descriptor.Control()
		if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
			return errors.New("unprotected lock directory ACL")
		}
		acl, _, err := descriptor.DACL()
		if err != nil || acl == nil {
			return errors.New("missing lock directory ACL")
		}
		// Inspect every ACE; a DACL with any unrecognized/foreign entry is
		// rejected rather than claiming that Windows mode bits enforce privacy.
		type aclHeader struct {
			Revision, Sbz1    byte
			Size, Count, Sbz2 uint16
		}
		count := (*aclHeader)(unsafe.Pointer(acl)).Count
		if count == 0 {
			return errors.New("empty lock directory ACL")
		}
		for i := uint16(0); i < count; i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(acl, uint32(i), &ace); err != nil || ace == nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
				return errors.New("unrecognized lock directory ACL entry")
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !sid.Equals(owner) && !sid.Equals(system) && !sid.Equals(admins) {
				return errors.New("unsafe lock directory ACL entry")
			}
		}
	}
	return nil
}
