//go:build !darwin

package activitycollect

import "github.com/Clockoli/cli/internal/activitystore"

// Fall back to the full prefix hash until a durable, non-user-restorable
// filesystem change counter is available for this platform.
func fileVersion(store *activitystore.Store, path string) (string, bool) {
	v, ok := PhysicalFileVersion(path)
	if !ok {
		return "", false
	}
	return store.ScopedID("jsonl-physical-version-v1", v), true
}
