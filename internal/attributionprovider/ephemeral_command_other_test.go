//go:build !darwin

package attributionprovider

import (
	"context"
	"errors"
	"testing"
)

// A relative program name must never launch a runner on these hosts.
func TestInferenceCommandUnavailableWithoutDarwinSandbox(t *testing.T) {
	for _, model := range []string{"synthetic", CodexCLIDefaultModel} {
		command, err := sandboxedCommand(context.Background(), "not-an-executable", "/empty", model, "/schema")
		if command != nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("relative path must fail closed for %q: command=%v err=%v", model, command, err)
		}
	}
}
