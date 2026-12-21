//go:build linux

package activitycollect

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"syscall"
)

// PhysicalFileVersion binds a regular file to its non-restorable change time.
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
	if !ok || !nowOK || stat.Ctim != now.Ctim {
		return "", false
	}
	h := sha256.New()
	fmt.Fprintf(h, "clockoli-physical-revision-v1:%d:%d:%d:%d:%d:%d", stat.Dev, stat.Ino, held.Size(), held.ModTime().UnixNano(), stat.Ctim.Sec, stat.Ctim.Nsec)
	return hex.EncodeToString(h.Sum(nil)), true
}
