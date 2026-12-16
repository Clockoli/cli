//go:build darwin || linux

package attributionprovider

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
)

// This is NOT host-level isolation. The CLI's read-only sandbox still allows
// model tools to read files (including ChatGPT auth) and may allow network
// access. Opt-in use accepts that residual risk; never pass private logs or
// advertise this command as credential isolation. The empty workspace and
// prompt prohibition are defense in depth, not security guarantees.
func sandboxedCommand(ctx context.Context, exe, work, model, schema string) (*exec.Cmd, error) {
	if runtime.GOOS == "linux" && !filepath.IsAbs(exe) {
		return nil, ErrUnavailable
	}
	args := invocationArgs(work, model, schema)
	command := exec.CommandContext(ctx, exe, args...)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// CommandContext otherwise kills only the leader; a tool-spawned child
	// could keep running after the timeout.
	command.Cancel = func() error { killSandboxGroup(command); return nil }
	return command, nil
}

func killSandboxGroup(command *exec.Cmd) {
	if command.Process != nil {
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	}
}
