//go:build !darwin && !linux && !windows

package attributionprovider

import (
	"context"
	"os/exec"
)

func sandboxedCommand(ctx context.Context, exe, work, model, schema string) (*exec.Cmd, error) {
	return nil, ErrUnavailable
}
func killSandboxGroup(*exec.Cmd) {}
