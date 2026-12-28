package clockoligit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseReference(t *testing.T) {
	for _, tc := range []struct{ input, remote, branch, port string }{
		{"Team/time-data", "git@github.com:Team/time-data.git", "", ""},
		{"https://github.com/Team/time-data.git/", "git@github.com:Team/time-data.git", "", ""},
		{"https://github.com/Team/time-data/tree/clockoli/users/42", "git@github.com:Team/time-data.git", "clockoli/users/42", ""},
		{"https://github.com/Team/time-data/tree/clockoli%2Fusers%2F42/", "git@github.com:Team/time-data.git", "clockoli/users/42", ""},
		{"git@github-team:Team/time-data.git", "git@github-team:Team/time-data.git", "", ""},
		{"ssh://git@ssh.github.com:443/Team/time-data.git", "ssh://git@ssh.github.com:443/Team/time-data.git", "", "443"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			ref, err := parseReference(tc.input)
			if err != nil || ref.remote != tc.remote || ref.coordinates != "Team/time-data" || ref.branch != tc.branch || ref.port != tc.port {
				t.Fatalf("reference %+v, error %v", ref, err)
			}
		})
	}
	for _, input := range []string{
		"", "https://other.test/Team/time-data", "https://name@github.com/Team/time-data",
		"ssh://someone@github.com/Team/time-data", "git@host;fake:team/repo",
		"ssh://git@host:99999/team/repo", "team/..", "team/repo?x=1",
		"https://github.com/team/repo/tree/clockoli/users/42/file",
		"https://github.com/team/repo/tree/clockoli/users/042",
	} {
		if _, err := parseReference(input); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestSSHIdentity(t *testing.T) {
	greeting := "Hi Fixture-User! You've successfully authenticated, but GitHub does not provide shell access.\r\n"
	login, err := authenticatedLogin(greeting, &commandError{code: 1, cause: errors.New("exit 1")})
	if login != "Fixture-User" || err != nil {
		t.Fatalf("login %q, error %v", login, err)
	}
	for _, value := range []string{"Hi owner/repo! You've successfully authenticated, but GitHub does not provide shell access.", greeting + greeting, "Permission denied"} {
		if _, err := authenticatedLogin(value, nil); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
	want := []string{"ssh", "-i", "/home/user/.ssh/work key", "-F", "/home/user/.ssh/config"}
	args, err := splitSSHCommand(`ssh -i '/home/user/.ssh/work key' -F "/home/user/.ssh/config"`)
	if err != nil || !reflect.DeepEqual(args, want) {
		t.Fatalf("args %#v, error %v", args, err)
	}
	if _, err := splitSSHCommand("ssh -i $NOT_A_LITERAL"); err == nil {
		t.Fatal("accepted shell expansion")
	}
}

const (
	fixtureRemote = "git@github-fixture:team/time.git"
	fixtureBranch = "clockoli/users/42"
	fixtureMarker = `{"repositoryFormatVersion":1,"createdAt":"2026-01-01T00:00:00.000Z","createdBy":{"id":42,"login":"Fixture-User"},"users":{"42":"Fixture-User","43":"Other"}}`
	fixtureOwner  = `{"version":1,"githubUserId":42,"storageLogin":"fixture-user"}`
	fixtureIndex  = `{"version":1,"storageLogin":"fixture-user","tasks":{"https://github.com/team/work/issues/1":{"totalSeconds":6,"sessionCount":1,"recordIds":["01ARZ3NDEKTSV4RRFFQ69G5FAV"],"title":"Fixture task","titleSourceId":"01ARZ3NDEKTSV4RRFFQ69G5FAV","titleStartedAt":"2026-01-01T00:10:10Z"}}}`
)

type gitFixture struct {
	bare, work string
}

func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runCommand(context.Background(), dir, os.Environ(), 256<<10, "git", args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(out)
}

func setupFixture(t *testing.T) gitFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake GitHub SSH transport fixture uses a POSIX executable")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	root := t.TempDir()
	f := gitFixture{bare: filepath.Join(root, "remote.git"), work: filepath.Join(root, "work")}
	config := filepath.Join(root, "gitconfig")
	ssh := filepath.Join(root, "fake ssh")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_SSH_COMMAND", quoteGitSSH(ssh)+" -i "+quoteGitSSH(filepath.Join(root, "work key")))
	t.Setenv("GIT_SSH_VARIANT", "ssh")
	t.Setenv("CLOCKOLI_TEST_FIXTURE", f.bare)
	t.Setenv("CLOCKOLI_TEST_SSH_FAILURE", "")
	t.Setenv("CLOCKOLI_TEST_READ_ONLY", "")
	t.Setenv("CLOCKOLI_TEST_SSH_LOG", filepath.Join(root, "ssh.log"))
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	// The fixture shell dispatches only the two expected commands to native Git.
	script := `#!/bin/sh
for arg in "$@"; do last="$arg"; done
case " $* " in
  *" BatchMode=yes "*" StrictHostKeyChecking=yes "*" git@github-fixture "*) ;;
  *) echo "unexpected SSH identity or options" >&2; exit 255 ;;
esac
[ "$CLOCKOLI_TEST_SSH_FAILURE" = 1 ] && { echo 'Permission denied (publickey).' >&2; exit 255; }
case "$last" in
  git@github-fixture)
    echo "Hi Fixture-User! You've successfully authenticated, but GitHub does not provide shell access." >&2
    exit 1 ;;
  "git-upload-pack 'team/time.git'") exec git-upload-pack "$CLOCKOLI_TEST_FIXTURE" ;;
  "git-receive-pack 'team/time.git'")
    echo "receive" >> "$CLOCKOLI_TEST_SSH_LOG"
    [ "$CLOCKOLI_TEST_READ_ONLY" = 1 ] && { echo "repository is read only" >&2; exit 1; }
    exec git-receive-pack "$CLOCKOLI_TEST_FIXTURE" ;;
esac
exit 255
`
	if err := os.WriteFile(ssh, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "config", "--global", "user.name", "Fixture Author")
	fixtureGit(t, root, "config", "--global", "user.email", "author@example.test")
	if err := os.Mkdir(f.work, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.work, "init", "-b", "shared/config")
	fixtureGit(t, root, "init", "--bare", f.bare)
	fixtureGit(t, f.bare, "config", "uploadpack.allowFilter", "true")
	if err := os.Mkdir(filepath.Join(f.work, ".clockoli"), 0700); err != nil {
		t.Fatal(err)
	}
	f.commit(t, "config.json", fixtureMarker)
	f.branch(t, fixtureBranch, fixtureOwner, fixtureIndex)
	f.branch(t, "clockoli/users/43", `{"version":1,"githubUserId":43,"storageLogin":"Other"}`, "")
	fixtureGit(t, f.bare, "symbolic-ref", "HEAD", "refs/heads/shared/config")
	fixtureGit(t, f.work, "push", f.bare, "refs/heads/shared/config")
	return f
}

func (f gitFixture) commit(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(".clockoli", name)
	if err := os.WriteFile(filepath.Join(f.work, path), []byte(content+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.work, "add", "--", path)
	fixtureGit(t, f.work, "commit", "-qm", name)
}

func (f gitFixture) branch(t *testing.T, branch, owner, index string) {
	t.Helper()
	fixtureGit(t, f.work, "checkout", "-qB", branch, "shared/config")
	if owner != "" {
		f.commit(t, "user.json", owner)
	}
	if index != "" {
		f.commit(t, "tasks.json", index)
	}
	fixtureGit(t, f.work, "push", "-f", f.bare, "refs/heads/"+branch)
}

func (f gitFixture) refs(t *testing.T) string {
	t.Helper()
	return fixtureGit(t, f.bare, "for-each-ref", "--format=%(refname) %(objectname)")
}

func TestInitializeGitConnection(t *testing.T) {
	f := setupFixture(t)
	previous := f.refs(t)
	root := privateTestRoot(t)
	globalConfig, err := os.ReadFile(os.Getenv("GIT_CONFIG_GLOBAL"))
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := initialize(context.Background(), root, strings.NewReader(fixtureRemote+"\nyes\n"), &output, runCommand); err != nil {
		t.Fatalf("init: %v\n%s", err, &output)
	}
	t.Log(output.String())
	for _, stage := range []string{
		"Authenticating with GitHub", "Resolving default and personal branches", "Downloading repository branch tips",
		"Verifying repository and personal branch ownership", "Reading and checking the personal task index",
		"Checking remote write access (dry run)",
	} {
		if !strings.Contains(output.String(), stage+" — done (") {
			t.Errorf("missing completed stage %q", stage)
		}
	}
	if strings.Contains(output.String(), "\r") {
		t.Error("redirected progress must use ordinary lines")
	}
	path := filepath.Join(root, connectionDir, configFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg configuration
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	want := configuration{1, "team/time", fixtureRemote, filepath.Join(root, connectionDir, "repository"), "shared/config",
		fixtureBranch, "Fixture-User", 42, "fixture-user", "verified", "verified", "verified", "preliminary"}
	if cfg != want {
		t.Fatalf("configuration %+v, want %+v", cfg, want)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("config permissions %v %v", info, err)
	}
	if actual := fixtureGit(t, cfg.LocalRepository, "rev-parse", "--is-shallow-repository"); actual != "true" {
		t.Fatalf("managed repository is not shallow: %s", actual)
	}
	if actual := fixtureGit(t, cfg.LocalRepository, "for-each-ref", "--format=%(refname)", "refs/heads"); actual != "" {
		t.Fatalf("commit probe created a local branch: %s", actual)
	}
	unchangedGlobal, err := os.ReadFile(os.Getenv("GIT_CONFIG_GLOBAL"))
	if err != nil || !bytes.Equal(globalConfig, unchangedGlobal) {
		t.Fatalf("Git global configuration changed: %v", err)
	}
	checkNoRemoteChange(t, f, previous)
	if err := initialize(context.Background(), root, strings.NewReader(""), io.Discard, runCommand); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("repeated init: %v", err)
	}
	persisted, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, persisted) {
		t.Fatalf("repeated init changed configuration: %v", err)
	}
}

func checkNoRemoteChange(t *testing.T, f gitFixture, before string) {
	t.Helper()
	if after := f.refs(t); before != after {
		t.Fatalf("remote refs changed: before %q, after %q", before, after)
	}
	log, err := os.ReadFile(os.Getenv("CLOCKOLI_TEST_SSH_LOG"))
	if err != nil || !strings.Contains(string(log), "receive") {
		t.Fatalf("fixture receive-pack was not contacted: %v", err)
	}
}

func TestGitInitRejections(t *testing.T) {
	f := setupFixture(t)
	init := func(t *testing.T, input, want string) {
		t.Helper()
		root := privateTestRoot(t)
		var output bytes.Buffer
		err := initialize(context.Background(), root, strings.NewReader(input), &output, runCommand)
		if want != "" && (err == nil || !strings.Contains(err.Error(), want)) || want == "" && err != nil {
			t.Fatalf("expected %q, got %v\n%s", want, err, &output)
		}
		if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
			t.Fatalf("failed or declined init left artifacts: %v %v", entries, err)
		}
	}
	t.Run("explicit branch belonging to another user", func(t *testing.T) {
		// The fixture uses the same host alias to implement transport. Bind the
		// ordinary branch URL back to the fixture at the command seam.
		ref, err := parseReference("https://github.com/team/time/tree/clockoli/users/43")
		if err != nil {
			t.Fatal(err)
		}
		// Exercise the full ownership lookup with an explicit remote branch.
		ref.host, ref.remote = "github-fixture", fixtureRemote
		g := gitClient{dir: f.work, run: runCommand, env: gitEnvironment()}
		if _, err := g.useSSH(context.Background(), ref); err != nil {
			t.Fatal(err)
		}
		fixtureGit(t, f.work, "update-ref", "refs/remotes/origin/clockoli/users/43", "refs/heads/clockoli/users/43")
		if _, err := g.owner(context.Background(), []string{ref.branch}, "Fixture-User", true); err == nil || !strings.Contains(err.Error(), "belongs to storage login") {
			t.Fatalf("explicit wrong owner: %v", err)
		}
	})
	t.Run("authentication required", func(t *testing.T) {
		t.Setenv("CLOCKOLI_TEST_SSH_FAILURE", "1")
		init(t, fixtureRemote+"\n", "Permission denied")
	})
	t.Run("inaccessible repository", func(t *testing.T) {
		t.Setenv("CLOCKOLI_TEST_FIXTURE", filepath.Join(t.TempDir(), "missing"))
		init(t, fixtureRemote+"\n", "cannot read repository refs")
	})
	t.Run("read only", func(t *testing.T) {
		t.Setenv("CLOCKOLI_TEST_READ_ONLY", "1")
		before := f.refs(t)
		init(t, fixtureRemote+"\ny\n", "push dry run failed")
		checkNoRemoteChange(t, f, before)
	})
	t.Run("declined", func(t *testing.T) { init(t, fixtureRemote+"\nno\n", "") })
	t.Run("EOF at confirmation", func(t *testing.T) { init(t, fixtureRemote+"\n", "interrupted") })
	t.Run("missing Git", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		init(t, fixtureRemote+"\n", "install Git")
	})
	t.Run("renamed account", func(t *testing.T) {
		f.branch(t, fixtureBranch, strings.ReplaceAll(fixtureOwner, "fixture-user", "Old-Login"), fixtureIndex)
		init(t, fixtureRemote+"\ny\n", "no verified personal branch matches")
		f.branch(t, fixtureBranch, fixtureOwner, fixtureIndex)
	})
	t.Run("bad task index", func(t *testing.T) {
		f.branch(t, fixtureBranch, fixtureOwner, strings.Replace(fixtureIndex, "fixture-user", "Old-Login", 1))
		init(t, fixtureRemote+"\ny\n", "invalid .clockoli/tasks.json")
		f.branch(t, fixtureBranch, fixtureOwner, fixtureIndex)
	})
	t.Run("missing owner", func(t *testing.T) {
		f.branch(t, "clockoli/users/44", "", "")
		defer fixtureGit(t, f.bare, "update-ref", "-d", "refs/heads/clockoli/users/44")
		init(t, fixtureRemote+"\ny\n", "lacks a regular .clockoli/user.json")
	})
	t.Run("malformed owner", func(t *testing.T) {
		f.branch(t, "clockoli/users/44", `{"version":2,"githubUserId":44,"storageLogin":"fixture-user"}`, "")
		defer fixtureGit(t, f.bare, "update-ref", "-d", "refs/heads/clockoli/users/44")
		init(t, fixtureRemote+"\ny\n", "malformed .clockoli/user.json")
	})
	t.Run("mismatched owner ID", func(t *testing.T) {
		f.branch(t, "clockoli/users/44", fixtureOwner, "")
		defer fixtureGit(t, f.bare, "update-ref", "-d", "refs/heads/clockoli/users/44")
		init(t, fixtureRemote+"\ny\n", "disagrees with the branch name")
	})
	t.Run("ambiguous owner", func(t *testing.T) {
		f.branch(t, "clockoli/users/44", strings.Replace(fixtureOwner, ":42", ":44", 1), "")
		defer fixtureGit(t, f.bare, "update-ref", "-d", "refs/heads/clockoli/users/44")
		init(t, fixtureRemote+"\ny\n", "multiple personal branches")
	})
	t.Run("invalid repository", func(t *testing.T) {
		fixtureGit(t, f.work, "checkout", "shared/config")
		f.commit(t, "config.json", `{"repositoryFormatVersion":99}`)
		fixtureGit(t, f.work, "push", f.bare, "refs/heads/shared/config")
		init(t, fixtureRemote+"\ny\n", "not a validated Clockoli time repository")
	})
}

func TestGitInitLocalAuthorSetup(t *testing.T) {
	f := setupFixture(t)
	fixtureGit(t, f.work, "config", "--global", "--unset", "user.name")
	fixtureGit(t, f.work, "config", "--global", "--unset", "user.email")
	root := privateTestRoot(t)
	input := strings.NewReader(fixtureRemote + "\nLocal Author\nlocal@example.test\nyes\n")
	if err := initialize(context.Background(), root, input, io.Discard, runCommand); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, connectionDir, "repository")
	if got := fixtureGit(t, dir, "config", "--local", "--get", "user.email"); got != "local@example.test" {
		t.Fatalf("commit identity was not configured locally: %q", got)
	}
}

func TestNonInteractiveSSHDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	<-ctx.Done()
	_, err := runCommand(ctx, t.TempDir(), gitEnvironment(), 1024, "git", "--version")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a bounded command, got %v", err)
	}
	if env := strings.Join(gitEnvironment(), "\n"); !strings.Contains(env, "GIT_TERMINAL_PROMPT=0") ||
		!strings.Contains(env, "GIT_ALLOW_PROTOCOL=ssh") {
		t.Fatal("Git command can prompt or use a non-SSH transport")
	}
}

func privateTestRoot(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clockoli")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGitInitCancelledDuringFetch(t *testing.T) {
	setupFixture(t)
	root := privateTestRoot(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner := func(ctx context.Context, dir string, env []string, limit int, program string, args ...string) (string, error) {
		if program == "git" && len(args) >= 3 && args[2] == "fetch" {
			cancel()
		}
		return runCommand(ctx, dir, env, limit, program, args...)
	}
	err := initialize(ctx, root, strings.NewReader(fixtureRemote+"\nyes\n"), io.Discard, runner)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation during fetch, got %v", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("interrupted initialization left artifacts: %v %v", entries, err)
	}
}
