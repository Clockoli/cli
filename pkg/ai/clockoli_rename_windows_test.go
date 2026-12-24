package ai

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

// A held Windows handle can prevent a rename before the identity check runs.
func windowsLockedRename(t *testing.T, err error) bool {
	t.Helper()
	if err == nil {
		return false
	}
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("unexpected rename failure: %v", err)
	}
	return true
}
