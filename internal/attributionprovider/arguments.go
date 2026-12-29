package attributionprovider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func sandboxedCommand(ctx context.Context, exe, work, model, schema string) (*exec.Cmd, error) {
	return codexCommand(ctx, exe, invocationArgs(work, model, schema)...)
}

func invocationArgs(work, model, schema string) []string {
	args := []string{"exec"}
	if model != CodexCLIDefaultModel {
		args = append(args, "--model", model)
	}
	args = append(args, "--sandbox", "read-only",
		"--config", `approval_policy="never"`,
		"--config", `forced_login_method="chatgpt"`, "--ephemeral",
		"--ignore-user-config", "--ignore-rules", "--skip-git-repo-check",
		"--json", "--output-schema", schema, "--cd", work, "-")
	return args
}
func executable(path string, info os.FileInfo) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Ext(path), ".exe")
	}
	return info.Mode().Perm()&0111 != 0
}

// Distinct drive roots cannot be nested. Retain the private workspace
// guard for the same drive and the existing minimal environment.
func outsideCheckout(cwd, base string) bool {
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.VolumeName(cwd), filepath.VolumeName(base)) {
		return true
	}
	rel, e := filepath.Rel(cwd, base)
	return e == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
func commandEnv(work string) ([]string, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return nil, e
	}
	home, e = filepath.EvalSymlinks(home)
	if e != nil {
		return nil, e
	}
	env := []string{"HOME=" + home, "TMPDIR=" + work, "TMP=" + work, "TEMP=" + work, "NO_COLOR=1"}
	if runtime.GOOS == "windows" {
		sys := os.Getenv("SystemRoot")
		if !filepath.IsAbs(sys) {
			return nil, ErrUnavailable
		}
		return append(env, "USERPROFILE="+home, "SystemRoot="+sys, "PATH="+filepath.Join(sys, "System32")), nil
	}
	node, e := exec.LookPath("node")
	if e != nil || !filepath.IsAbs(node) {
		return nil, ErrUnavailable
	}
	return append(env, "PATH="+filepath.Dir(node)+":/usr/bin:/bin"), nil
}

func privateWorkspace(base string) (string, error) {
	var tag [16]byte
	if _, e := rand.Read(tag[:]); e != nil {
		return "", e
	}
	path := filepath.Join(base, "clockoli-attribution-"+hex.EncodeToString(tag[:]))
	return path, privatefs.Mkdir(path, 0700)
}
