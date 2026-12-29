//go:build !windows

package ai

import "testing"

func windowsLockedRename(_ *testing.T, _ error) bool { return false }
