package ai

import (
	"errors"
	"os"
)

// CheckHermesSourceSealed requires a self-contained SQLite file for a
// hash-bound curated replay. Read-only SQLite can still observe committed WAL
// rows that are not represented by a hash of the main database file.
func CheckHermesSourceSealed(path string) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		_, err := os.Lstat(path + suffix)
		if err == nil || !errors.Is(err, os.ErrNotExist) {
			return errors.New("curated Hermes source has an unverified sidecar")
		}
	}
	return nil
}
