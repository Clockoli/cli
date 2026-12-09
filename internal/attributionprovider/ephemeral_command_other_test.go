//go:build !darwin

package attributionprovider

import (
	"context"
	"errors"
	"testing"
)

// An unsupported host must not accidentally enable a non-ephemeral runner.
func TestInferenceCommandUnavailableWithoutDarwinSandbox(t *testing.T) {
	for _, model := range []string{"synthetic", CodexCLIDefaultModel} {
		command, err := sandboxedCommand(context.Background(), "not-an-executable", "/empty", model, "/schema")
		if command != nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("unsupported platform must fail closed for %q: command=%v err=%v", model, command, err)
		}
	}
}
