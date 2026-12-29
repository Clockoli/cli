//go:build !darwin && !linux && !windows

package attributionprovider

import (
	"context"
	"os/exec"
)

func codexCommand(ctx context.Context, exe string, args ...string) (*exec.Cmd, error) {
	return nil, ErrUnavailable
}
func killSandboxGroup(*exec.Cmd) {}
