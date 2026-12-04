//go:build !darwin

package attributionprovider

import (
	"context"
	"os/exec"
)

func sandboxedCommand(context.Context, string, string) (*exec.Cmd, error) { return nil, ErrUnavailable }
func killSandboxGroup(*exec.Cmd)                                          {}
