//go:build darwin

package attributionprovider

import (
	"context"
	"os/exec"
)

// The previous Seatbelt profile allowed a model-available shell to read the
// user's Codex auth file and make outbound network requests. An authenticated
// provider cannot run until credentials are isolated from model tools and that
// boundary is proven with denied-access tests on each supported host.
func sandboxedCommand(context.Context, string, string) (*exec.Cmd, error) { return nil, ErrUnavailable }
func killSandboxGroup(*exec.Cmd)                                          {}
