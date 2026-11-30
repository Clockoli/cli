//go:build darwin

package activitystore

import (
	"encoding/binary"
	"errors"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

func makePrivateDir(path string) error { return os.MkdirAll(path, 0700) }
func createPrivateFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
}

func checkDirectory(path string, private bool) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || (private && info.Mode().Perm() != 0700) {
		return errors.New("unsafe directory mode")
	}
	return noDarwinACL(path)
}
func checkPrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return errors.New("unsafe file mode")
	}
	return noDarwinACL(path)
}
func checkPrivateSidecar(path string) error { return checkPrivateFile(path) }

// getattrlist returns the kernel's extended file security (kauth_filesec),
// not an ordinary xattr. Reject *every* ACL entry, including deny-only ACEs:
// deciding which rights an inherited ACE grants is not a safe privacy test.
// The returned-attrs bitmap distinguishes an absent security attribute from
// a returned filesec; syscall errors and malformed/truncated results fail closed.
func noDarwinACL(path string) error {
	unsafeACL := errors.New("unsafe filesystem ACL")
	p, err := unix.BytePtrFromString(path)
	if err != nil {
		return unsafeACL
	}
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Commonattr: unix.ATTR_CMN_RETURNED_ATTRS | unix.ATTR_CMN_EXTENDED_SECURITY}
	var buf [8192]byte
	_, _, errno := unix.Syscall6(unix.SYS_GETATTRLIST,
		uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&attrs)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
		unix.FSOPT_NOFOLLOW|unix.FSOPT_REPORT_FULLSIZE, 0)
	runtime.KeepAlive(p)
	runtime.KeepAlive(attrs)
	runtime.KeepAlive(buf)
	if errno != 0 {
		return unsafeACL
	}
	length := binary.LittleEndian.Uint32(buf[0:4])
	// Returned attributes are 20 bytes, starting immediately after length.
	if length < 24 || length > uint32(len(buf)) ||
		binary.LittleEndian.Uint32(buf[4:8])&unix.ATTR_CMN_RETURNED_ATTRS == 0 {
		return unsafeACL
	}
	if binary.LittleEndian.Uint32(buf[4:8])&unix.ATTR_CMN_EXTENDED_SECURITY == 0 {
		return nil // Kernel reports no extended file security on this object.
	}
	// attrreference_t follows the returned-attrs bitmap. Its offset is
	// relative to the reference itself; the length includes a kauth_filesec.
	if length < 32 {
		return unsafeACL
	}
	offset := int(int32(binary.LittleEndian.Uint32(buf[24:28])))
	size := int(binary.LittleEndian.Uint32(buf[28:32]))
	start := 24 + offset
	if size < 44 || start < 32 || start > int(length) || size > int(length)-start {
		return unsafeACL
	}
	// kauth_filesec: magic (4), owner GUID (16), group GUID (16),
	// kauth_acl.entrycount (4), flags (4). Even a zero-entry ACL may
	// contain inheritance flags; only the explicit NOACL sentinel is safe.
	if binary.LittleEndian.Uint32(buf[start:start+4]) != 0x012cc16d ||
		binary.LittleEndian.Uint32(buf[start+36:start+40]) != ^uint32(0) {
		return unsafeACL
	}
	return nil
}
