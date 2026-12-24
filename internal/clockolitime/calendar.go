package clockolitime

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const CalendarFile = "task-work.v1.json"

func calendarRoot(path string) (*os.Root, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Base(path) != "bridge" {
		return nil, errBridgeRequest
	}
	parent, err := authorizedRoot(filepath.Dir(path))
	if err != nil {
		return nil, errBridgeRequest
	}
	defer parent.Close()
	info, err := parent.Stat(".")
	if err != nil || privatefs.Perm(parent.Name(), info) != 0700 {
		return nil, errBridgeRequest
	}
	dir, err := checkedChild(parent, "bridge", "")
	if err != nil {
		return nil, errBridgeRequest
	}
	info, err = dir.Stat(".")
	if err != nil || privatefs.Perm(dir.Name(), info) != 0700 {
		dir.Close()
		return nil, errBridgeRequest
	}
	return dir, nil
}

// LatestLocalTransport never requests a refresh or falls back across invalid,
// expired or ambiguous generations. A running timer is not a completed entry.
func LatestLocalTransport(path string) (TransportSnapshot, error) {
	nonce, _, err := LatestLocalTransportMarker(path)
	if err != nil {
		return TransportSnapshot{}, err
	}
	return LoadTransport(path, nonce)
}

// LatestLocalTransportMarker identifies the same recent candidate as
// LatestLocalTransport. The caller must LoadTransport before consuming it.
func LatestLocalTransportMarker(path string) (string, time.Time, error) {
	dir, err := calendarRoot(path)
	if err != nil {
		return "", time.Time{}, err
	}
	defer dir.Close()
	f, err := dir.Open(".")
	if err != nil {
		return "", time.Time{}, errBridgeRequest
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return "", time.Time{}, errBridgeRequest
	}
	var nonce string
	var newest time.Time
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".complete.json")
		if !ok || !transportNonceRE.MatchString(name) {
			continue
		}
		info, e := entry.Info()
		if e != nil || !info.Mode().IsRegular() {
			return "", time.Time{}, errBridgeRequest
		}
		when := info.ModTime()
		if when.Equal(newest) {
			nonce = ""
		}
		if when.After(newest) {
			nonce, newest = name, when
		}
	}
	if age := time.Since(newest); nonce == "" || age < 0 || age > 24*time.Hour {
		return "", time.Time{}, errBridgeRequest
	}
	return nonce, newest, nil
}

// Only the private result is replaced. Never touch extension exports, the
// request marker, the running timer, or an arbitrary path supplied by a reader.
func WriteCalendar(t TransportSnapshot, data []byte) error {
	if len(data) == 0 || len(data) > 2<<20 || !transportNonceRE.MatchString(filepath.Base(t.Directory)) {
		return errBridgeRequest
	}
	return writeProjection(filepath.Dir(t.Directory), CalendarFile, data)
}
func WriteCalendarHealth(path string, data []byte) error {
	if len(data) == 0 || len(data) > 1024 {
		return errBridgeRequest
	}
	return writeProjection(path, "task-work.status.json", data)
}
func writeProjection(path, name string, data []byte) error {
	dir, e := calendarRoot(path)
	if e != nil {
		return e
	}
	defer dir.Close()
	if info, e := dir.Lstat(name); e == nil && (!info.Mode().IsRegular() || privatefs.Perm(filepath.Join(dir.Name(), name), info) != 0600) || e != nil && !errors.Is(e, os.ErrNotExist) {
		return errBridgeRequest
	}
	var salt [16]byte
	if _, e = rand.Read(salt[:]); e != nil {
		return errBridgeRequest
	}
	tmp := ".work-" + hex.EncodeToString(salt[:])
	f, e := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return errBridgeRequest
	}
	defer dir.Remove(tmp)
	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e != nil || closeErr != nil || dir.Rename(tmp, name) != nil {
		return errBridgeRequest
	}
	return bridgeSyncDir(dir)
}
