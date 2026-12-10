//go:build !darwin

package activitycollect

import "github.com/Clockoli/cli/internal/activitystore"

// Fall back to the full prefix hash until a durable, non-user-restorable
// filesystem change counter is available for this platform.
func fileVersion(_ *activitystore.Store, _ string) (string, bool) {
	return "", false
}
