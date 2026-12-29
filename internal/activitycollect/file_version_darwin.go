//go:build darwin

package activitycollect

import (
	"os"
	"strconv"
	"syscall"

	"github.com/Clockoli/cli/internal/activitystore"
)

// fileVersion uses the filesystem's change time (not user-restorable mtime),
// device and inode. If any signal is unavailable, collection hashes normally.
func fileVersion(store *activitystore.Store, path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	held, err := f.Stat()
	if err != nil || !held.Mode().IsRegular() {
		return "", false
	}
	atPath, err := os.Stat(path)
	if err != nil || !os.SameFile(held, atPath) || held.Size() != atPath.Size() || !held.ModTime().Equal(atPath.ModTime()) {
		return "", false
	}
	stat, ok := held.Sys().(*syscall.Stat_t)
	pathStat, pathOK := atPath.Sys().(*syscall.Stat_t)
	if !ok || !pathOK || stat.Ctimespec != pathStat.Ctimespec {
		return "", false
	}
	// The digest prevents storing physical identifiers, paths or timestamps.
	return store.ScopedID("jsonl-physical-version-v1",
		strconv.FormatUint(uint64(stat.Dev), 10), strconv.FormatUint(stat.Ino, 10),
		strconv.FormatInt(held.Size(), 10), strconv.FormatInt(held.ModTime().UnixNano(), 10),
		strconv.FormatInt(stat.Ctimespec.Sec, 10), strconv.FormatInt(stat.Ctimespec.Nsec, 10)), true
}
