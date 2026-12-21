package ai

import (
	"os"
	"testing"
)

// Synthetic HOME fixtures must not fall through to a caller's live provider DB.
func TestMain(m *testing.M) {
	if err := os.Unsetenv("HERMES_HOME"); err != nil {
		os.Exit(1)
	}
	if err := os.Unsetenv("LOCALAPPDATA"); err != nil {
		os.Exit(1)
	}
	os.Exit(m.Run())
}
