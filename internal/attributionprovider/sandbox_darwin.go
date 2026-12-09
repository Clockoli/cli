//go:build darwin

package attributionprovider

import (
	"context"
	"os/exec"
	"syscall"
)

// This is NOT host-level isolation. The CLI's read-only sandbox still allows
// model tools to read files (including ChatGPT auth) and may allow network
// access. Opt-in use accepts that residual risk; never pass private logs or
// advertise this command as credential isolation. The empty workspace and
// prompt prohibition are defense in depth, not security guarantees.
func sandboxedCommand(ctx context.Context, exe, work, model, schema string) (*exec.Cmd, error) {
	args := []string{"exec"}
	if model != CodexCLIDefaultModel {
		args = append(args, "--model", model)
	}
	args = append(args, "--sandbox", "read-only",
		"--config", `approval_policy="never"`,
		"--config", `forced_login_method="chatgpt"`, "--ephemeral",
		"--ignore-user-config", "--ignore-rules", "--skip-git-repo-check",
		"--json", "--output-schema", schema, "--cd", work, "-")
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
