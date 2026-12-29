package clockoligit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const commandTimeout = 45 * time.Second

type commandRunner func(context.Context, string, []string, int, string, ...string) (string, error)

type gitClient struct {
	dir string
	run commandRunner
	env []string
}

func gitEnvironment() []string {
	var env []string
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		switch strings.ToUpper(key) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE",
			"GIT_QUARANTINE_PATH", "GIT_CONFIG", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS",
			"GIT_TRACE", "GIT_TRACE_PACKET", "GIT_TRACE2", "GIT_TRACE2_EVENT", "GIT_TRACE2_PERF":
			continue
		}
		env = append(env, item)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=ssh", "LC_ALL=C")
}

type cappedBuffer struct {
	bytes.Buffer
	limit    int
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	count := len(p)
	if remaining := b.limit - b.Len(); len(p) > remaining {
		p, b.overflow = p[:remaining], true
	}
	_, _ = b.Buffer.Write(p)
	return count, nil
}

type commandError struct {
	code   int
	detail string
	cause  error
}

func (e *commandError) Error() string {
	if e.detail != "" {
		return fmt.Sprintf("%v (%s)", e.cause, e.detail)
	}
	return e.cause.Error()
}

func runCommand(ctx context.Context, dir string, env []string, limit int, program string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, time.Second
	out := cappedBuffer{limit: limit}
	diagnostic := cappedBuffer{limit: 4096}
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if out.overflow {
		return "", errors.New("command output exceeded the validation limit")
	}
	if err != nil {
		var exit *exec.ExitError
		code := -1
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		return out.String(), &commandError{code: code, detail: strings.TrimSpace(diagnostic.String()), cause: err}
	}
	return out.String(), nil
}

func (g gitClient) git(ctx context.Context, args ...string) (string, error) {
	return g.gitBounded(ctx, 256<<10, args...)
}

func (g gitClient) gitBounded(ctx context.Context, limit int, args ...string) (string, error) {
	return g.run(ctx, g.dir, g.env, limit, "git", append([]string{"-c", "core.hooksPath=" + filepath.Join(g.dir, ".clockoli-disabled-hooks")}, args...)...)
}

func exitCode(err error, code int) bool {
	var command *commandError
	return errors.As(err, &command) && command.code == code
}

var sshGreeting = regexp.MustCompile(`(?m)^Hi ([A-Za-z0-9-]+)! You've successfully authenticated, but GitHub does not provide shell access\.\r?$`)

func authenticatedLogin(output string, err error) (string, error) {
	if err == nil || exitCode(err, 1) {
		if match := sshGreeting.FindStringSubmatch(output); match != nil && loginPattern.MatchString(match[1]) &&
			len(sshGreeting.FindAllString(output, 2)) == 1 {
			return match[1], nil
		}
	}
	if err == nil {
		err = errors.New("GitHub did not identify a user account")
	}
	return "", fmt.Errorf("GitHub SSH identity check failed: %w. Check the host key and SSH account with ssh -T, then make the key available without a prompt", err)
}

// OpenSSH command settings commonly include flags and quoted paths. Reject shell
// expressions so Git and the account probe always execute the same argv.
func splitSSHCommand(value string) ([]string, error) {
	var args []string
	var word strings.Builder
	var quote rune
	active := false
	for _, c := range value {
		switch {
		case c == '\n' || c == '\r' || strings.ContainsRune("`$;&|<>", c):
			return nil, errors.New("use an OpenSSH command with literal arguments, or configure a Host alias in ~/.ssh/config")
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				word.WriteRune(c)
			}
		case c == '\'' || c == '"':
			quote, active = c, true
		case c == ' ' || c == '\t':
			if active {
				args = append(args, word.String())
				word.Reset()
				active = false
			}
		case c == '\\' && runtime.GOOS != "windows":
			return nil, errors.New("quote paths in the SSH command or use a Host alias in ~/.ssh/config")
		default:
			word.WriteRune(c)
			active = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote in the SSH command")
	}
	if active {
		args = append(args, word.String())
	}
	if len(args) == 0 || args[0] == "" {
		return nil, errors.New("no OpenSSH command configured")
	}
	return args, nil
}

func quoteGitSSH(word string) string { return "'" + strings.ReplaceAll(word, "'", "'\"'\"'") + "'" }

func (g *gitClient) useSSH(ctx context.Context, ref reference) (string, error) {
	var argv []string
	command, configured := os.LookupEnv("GIT_SSH_COMMAND")
	if !configured {
		raw, err := g.git(ctx, "config", "--get", "core.sshCommand")
		if err != nil && !exitCode(err, 1) {
			return "", fmt.Errorf("read Git SSH configuration: %w", err)
		}
		command, configured = strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r"), err == nil
	}
	if configured {
		var err error
		argv, err = splitSSHCommand(command)
		if err != nil {
			return "", err
		}
	} else if path := os.Getenv("GIT_SSH"); path != "" {
		argv = []string{path}
	} else {
		argv = []string{"ssh"}
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return "", fmt.Errorf("install OpenSSH or fix Git's SSH executable: %w", err)
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("Git's SSH executable must resolve to an absolute path")
	}
	if variant := os.Getenv("GIT_SSH_VARIANT"); variant != "" && variant != "ssh" && variant != "auto" {
		return "", fmt.Errorf("SSH variant %q is unsupported; configure Git to use OpenSSH", variant)
	}
	if raw, err := g.git(ctx, "config", "--get", "ssh.variant"); err == nil {
		if variant := strings.TrimSpace(raw); variant != "ssh" && variant != "auto" && os.Getenv("GIT_SSH_VARIANT") == "" {
			return "", fmt.Errorf("SSH variant %q is unsupported; configure Git to use OpenSSH", variant)
		}
	} else if !exitCode(err, 1) {
		return "", fmt.Errorf("read Git SSH variant: %w", err)
	}
	// Set these first so an inherited OpenSSH option cannot enable prompts.
	args := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=10", "-o", "PermitLocalCommand=no",
		"-o", "ClearAllForwardings=yes", "-o", "UpdateHostKeys=no"}
	args = append(args, argv[1:]...)
	words := []string{quoteGitSSH(filepath.ToSlash(path))}
	for _, arg := range args {
		words = append(words, quoteGitSSH(arg))
	}
	g.env = append(g.env, "GIT_SSH_VARIANT=ssh", "GIT_SSH_COMMAND="+strings.Join(words, " "))
	probe := append(append([]string{}, args...), "-T")
	if ref.port != "" {
		probe = append(probe, "-p", ref.port)
	}
	probe = append(probe, "git@"+ref.host)
	out, err := g.run(ctx, g.dir, g.env, 16<<10, path, probe...)
	var failed *commandError
	if errors.As(err, &failed) {
		out += "\n" + failed.detail
	}
	return authenticatedLogin(out, err)
}

type remoteBranches struct {
	defaultBranch string
	personal      []string
}

var oidPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func (g gitClient) branches(ctx context.Context, ref reference) (remoteBranches, error) {
	var branches remoteBranches
	effective, err := g.git(ctx, "ls-remote", "--get-url", ref.remote)
	if err != nil || strings.TrimSpace(effective) != ref.remote {
		return branches, errors.New("Git rewrites the selected fetch URL; enter the intended SSH repository URL or use an OpenSSH Host alias so the identity and repository use the same connection")
	}
	pattern := "refs/heads/" + personalPrefix + "*"
	if ref.branch != "" {
		pattern = "refs/heads/" + ref.branch
	}
	raw, err := g.git(ctx, "ls-remote", "--symref", ref.remote, "HEAD", pattern)
	if err != nil {
		return branches, fmt.Errorf("cannot read repository refs; check its URL and your GitHub permissions: %w", err)
	}
	var head bool
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		left, right, found := strings.Cut(strings.TrimSuffix(line, "\r"), "\t")
		if !found {
			continue
		}
		switch {
		case right == "HEAD" && strings.HasPrefix(left, "ref: refs/heads/"):
			branches.defaultBranch = strings.TrimPrefix(left, "ref: refs/heads/")
		case right == "HEAD" && oidPattern.MatchString(left):
			head = true
		case strings.HasPrefix(right, "refs/heads/"+personalPrefix) && oidPattern.MatchString(left):
			branch := strings.TrimPrefix(right, "refs/heads/")
			if ref.branch == "" || branch == ref.branch {
				if _, ok := personalID(branch); !ok {
					return branches, fmt.Errorf("invalid personal branch name %q", branch)
				}
				branches.personal = append(branches.personal, branch)
			}
		}
	}
	if _, err := g.git(ctx, "check-ref-format", "refs/heads/"+branches.defaultBranch); err != nil || !head {
		return branches, errors.New("cannot discover an existing default branch; initialize the repository through Clockoli first")
	}
	if len(branches.personal) == 0 {
		return branches, errors.New("no existing Clockoli personal branch found; check the URL or set up your personal branch in Clockoli")
	}
	if len(branches.personal) > 1000 {
		return branches, errors.New("more than 1000 personal branches; use the direct storage branch URL")
	}
	return branches, nil
}

func (g gitClient) gitFile(ctx context.Context, branch, file string, limit int) ([]byte, error) {
	object := "refs/remotes/origin/" + branch + ":" + file
	kind, err := g.git(ctx, "ls-tree", "refs/remotes/origin/"+branch, "--", file)
	if err != nil || !(strings.HasPrefix(kind, "100644 blob ") || strings.HasPrefix(kind, "100755 blob ")) {
		return nil, fmt.Errorf("%s lacks a regular %s", branch, file)
	}
	size, err := g.git(ctx, "cat-file", "-s", object)
	count, numberErr := strconv.ParseInt(strings.TrimSpace(size), 10, 64)
	if err != nil || numberErr != nil || count < 0 || count > int64(limit) {
		return nil, fmt.Errorf("%s has an unreadable or oversized %s", branch, file)
	}
	value, err := g.gitBounded(ctx, limit, "cat-file", "blob", object)
	if err != nil {
		return nil, fmt.Errorf("read %s on %s: %w", file, branch, err)
	}
	return []byte(value), nil
}
