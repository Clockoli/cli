//go:build darwin

package activitycollect

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"syscall"
)

// PhysicalFileVersion identifies one regular file revision without reading its
// contents. A missing dependable change time fails closed, rather than using
// restorable mtime alone. Call again after consuming the file to detect races.
func PhysicalFileVersion(path string) (string, bool) {
	link, err := os.Lstat(path)
	if err != nil || !link.Mode().IsRegular() {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil || !held.Mode().IsRegular() || !os.SameFile(link, held) {
		return "", false
	}
	atPath, err := os.Lstat(path)
	if err != nil || !atPath.Mode().IsRegular() || !os.SameFile(held, atPath) || held.Size() != atPath.Size() || !held.ModTime().Equal(atPath.ModTime()) {
		return "", false
	}
	stat, ok := held.Sys().(*syscall.Stat_t)
	now, nowOK := atPath.Sys().(*syscall.Stat_t)
	if !ok || !nowOK || stat.Ctimespec != now.Ctimespec {
		return "", false
	}
	h := sha256.New()
	fmt.Fprintf(h, "clockoli-physical-revision-v1:%d:%d:%d:%d:%d:%d", stat.Dev, stat.Ino, held.Size(), held.ModTime().UnixNano(), stat.Ctimespec.Sec, stat.Ctimespec.Nsec)
	return hex.EncodeToString(h.Sum(nil)), true
}
