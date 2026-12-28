package clockoli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockoligit"
)

func TestPublicHelpShowsOnlyLifecycle(t *testing.T) {
	var out, diag bytes.Buffer
	if code := Run([]string{"--help"}, &out, &diag); code != 0 || !strings.Contains(out.String(), "init | start | stop | status") || strings.Contains(out.String(), "attribution") {
		t.Fatalf("unexpected help %d: %s %s", code, out.String(), diag.String())
	}
}

func TestFreshGitLifecycleNeedsOnlyInitAndStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture implements Git SSH with a POSIX executable")
	}
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip("Git unavailable")
	}
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	if err = os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(base, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_SSH_VARIANT", "ssh")
	t.Setenv("TZ", "Europe/Podgorica")
	remote, work := filepath.Join(base, "remote.git"), filepath.Join(base, "work")
	git := func(dir string, args ...string) string {
		t.Helper()
		c := exec.CommandContext(ctx, "git", args...)
		c.Dir = dir
		b, e := c.CombinedOutput()
		if e != nil {
			t.Fatalf("git %v: %v %s", args, e, b)
		}
		return strings.TrimSpace(string(b))
	}
	git(base, "config", "--global", "user.name", "Fixture")
	git(base, "config", "--global", "user.email", "fixture@example.test")
	git(base, "init", "--bare", remote)
	git(remote, "config", "uploadpack.allowFilter", "true")
	git(remote, "config", "uploadpack.allowAnySHA1InWant", "true")
	git(remote, "symbolic-ref", "HEAD", "refs/heads/main")
	git(base, "init", "-b", "main", work)
	marker := filepath.Join(work, ".clockoli")
	if err = os.Mkdir(marker, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(marker, name), []byte(text+"\n"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("config.json", `{"repositoryFormatVersion":1,"createdAt":"2026-01-01T00:00:00.000Z","createdBy":{"id":42,"login":"fixture"},"users":{"42":"fixture"}}`)
	git(work, "add", ".")
	git(work, "commit", "-m", "shared")
	git(work, "push", remote, "main")
	git(work, "checkout", "-b", "clockoli/users/42")
	write("user.json", `{"version":1,"githubUserId":42,"storageLogin":"fixture"}`)
	write("tasks.json", `{"version":1,"storageLogin":"fixture","tasks":{}}`)
	git(work, "add", ".")
	git(work, "commit", "-m", "personal")
	git(work, "push", remote, "clockoli/users/42")
	ref := git(remote, "rev-parse", "refs/heads/clockoli/users/42")
	ssh := filepath.Join(base, "ssh")
	if err = os.WriteFile(ssh, []byte(`#!/bin/sh
for arg in "$@"; do last="$arg"; done
[ "$CLOCKOLI_FIXTURE_OFFLINE" = 1 ] && exit 255
case "$last" in
 git@clockoli-fixture) echo "Hi fixture! You've successfully authenticated, but GitHub does not provide shell access." >&2; exit 1 ;;
 "git-upload-pack 'team/time.git'") exec git-upload-pack "$CLOCKOLI_FIXTURE_REMOTE" ;;
 "git-receive-pack 'team/time.git'") exec git-receive-pack "$CLOCKOLI_FIXTURE_REMOTE" ;;
esac
exit 255
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", ssh)
	t.Setenv("CLOCKOLI_FIXTURE_REMOTE", remote)
	put := filepath.Join(base, "codex")
	if err = os.WriteFile(put, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", base+string(os.PathListSeparator)+os.Getenv("PATH"))
	installed, running := false, false
	var creates, resumes, pauses int
	s := func(_ string) (backgroundScheduler, error) {
		return backgroundScheduler{
			status: func() (bool, bool) { return installed, running },
			enable: func(j backgroundJob) error {
				if installed || j.collect != 3*time.Minute || j.match != 30*time.Minute {
					return errors.New("duplicate or incorrect job")
				}
				installed, running = true, true
				creates++
				return nil
			},
			resume: func() error { running = true; resumes++; return nil },
			pause: func() error {
				if running {
					pauses++
				}
				running = false
				return nil
			},
		}, nil
	}
	var out bytes.Buffer
	run := func(cmd, input string) error {
		return runLifecycleWithScheduler(ctx, cmd, strings.NewReader(input), &out, s)
	}
	if e := run("start", ""); e == nil {
		t.Fatal("uninitialized start succeeded")
	}
	t.Setenv("CLOCKOLI_FIXTURE_OFFLINE", "1")
	if e := run("init", "git@clockoli-fixture:team/time.git\ny\n"); e == nil {
		t.Fatal("offline initialization succeeded")
	}
	t.Setenv("CLOCKOLI_FIXTURE_OFFLINE", "0")
	if e := run("init", "git@clockoli-fixture:team/time.git\ny\n"); e != nil {
		t.Fatalf("%v\n%s", e, out.String())
	}
	if e := run("init", ""); e != nil || installed || attributionRunHasConsent() {
		t.Fatalf("repeated init changed tracking: %v", e)
	}
	t1, e := clockoligit.AIStatus()
	if e != nil || t1.Enabled || t1.Timezone != "Europe/Podgorica" {
		t.Fatalf("init output state %+v, %v", t1, e)
	}
	snap, _, e := clockoligit.AttributionInput(ctx)
	if e != nil || snap.Repository.ID != 0 || !strings.HasPrefix(snap.LedgerDestination(), "git:ssh:") || snap.Directory != "" {
		t.Fatalf("fresh native scope: %+v %v", snap, e)
	}
	for _, cmd := range []string{"start", "start", "status", "stop", "stop", "status", "start"} {
		if e := run(cmd, ""); e != nil {
			t.Fatalf("%s: %v\n%s", cmd, e, out.String())
		}
	}
	for _, line := range []string{"Clockoli background service started.", "preceding seven days", "Attribution provider: Codex CLI", "clockoli status"} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("missing startup detail %q", line)
		}
	}
	if creates != 1 || resumes != 1 || pauses != 1 || !running {
		t.Fatalf("lifecycle %d %d %d %t", creates, resumes, pauses, running)
	}
	t2, e := clockoligit.AIStatus()
	if e != nil || !t2.Enabled || !attributionRunHasConsent() {
		t.Fatalf("start did not activate complete workflow: %+v %v", t2, e)
	}
	if git(remote, "rev-parse", "refs/heads/clockoli/users/42") != ref {
		t.Fatal("init/stop/status or the fake scheduler changed the branch")
	}
	t.Log(out.String())
}
