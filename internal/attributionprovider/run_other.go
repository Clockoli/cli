//go:build !windows

package attributionprovider

import "os/exec"

func runSandbox(cmd *exec.Cmd) error { return cmd.Run() }
