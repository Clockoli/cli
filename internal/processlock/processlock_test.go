package processlock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestProcessHelper(t *testing.T) {
	if os.Getenv("CLOCKOLI_LOCK_HELPER") != "1" {
		return
	}
	target := os.Getenv("CLOCKOLI_LOCK_TARGET")
	lock, err := AcquireForFile(context.Background(), target, "config", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	fmt.Fprintln(os.Stdout, "LOCK_READY")
	// Parent terminates this process to test automatic OS recovery.
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestCrossProcessContentionAndCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "internal.cfg")
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessHelper$")
	cmd.Env = append(os.Environ(), "CLOCKOLI_LOCK_HELPER=1", "CLOCKOLI_LOCK_TARGET="+target)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	ready := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- strings.TrimSpace(line) }()
	select {
	case line := <-ready:
		if line != "LOCK_READY" {
			t.Fatalf("helper: %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("helper did not lock")
	}
	ctx := context.Background()
	started := time.Now()
	_, err = AcquireForFile(ctx, target, "config", 30*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want deadline, got %v", err)
	}
	if time.Since(started) < 20*time.Millisecond {
		t.Fatal("timeout did not wait")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = AcquireForFile(cancelled, target, "config", 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled, got %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	lock, err := AcquireForFile(ctx, target, "config", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	lock.Release()
	lock.Release()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("target directory was dirtied by lock files: %v", entries)
	}
}

func TestNamespaceAndDistinctNames(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	target := filepath.Join(dir, "internal.cfg")
	lock, err := AcquireForFile(ctx, target, "ai-first", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	root, err := userLockRoot()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(lock.file.Path()) != root || strings.Contains(lock.file.Path(), target) {
		t.Fatal("lock must live in private account root with opaque target identity")
	}
	defer lock.Release()
	other, err := AcquireForFile(ctx, target, "ai-second", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	other.Release()
	if _, err := AcquireForFile(ctx, target, "bad/name", time.Second); err == nil {
		t.Fatal("accepted unsafe name")
	}
	if _, err := AcquireForFile(ctx, target, "config", -time.Second); err == nil {
		t.Fatal("accepted negative timeout")
	}
	if _, err := os.Stat(filepath.Join(dir, "config.lock")); !os.IsNotExist(err) {
		t.Fatalf("unexpected lock file %v", err)
	}
}

func TestMissingParentUsesFutureTargetIdentityWithoutCreatingDirectory(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "not-created", "nested")
	target := filepath.Join(parent, "internal.cfg")
	lock, err := AcquireForFile(t.Context(), target, "ai-sync", time.Second)
	if err != nil {
		t.Fatalf("missing config parent prevented locking: %v", err)
	}
	defer lock.Release()
	if _, err := os.Lstat(filepath.Join(root, "not-created")); !os.IsNotExist(err) {
		t.Fatal("lock acquisition created the target directory")
	}
	_, err = AcquireForFile(t.Context(), target, "ai-sync", 15*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("future target had inconsistent lock identity: %v", err)
	}
}

func TestMissingParentRejectsMalformedAncestor(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "file-parent")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(blocked, "nested", "internal.cfg")}
	if err := os.Symlink(filepath.Join(root, "absent"), filepath.Join(root, "dangling")); err == nil {
		paths = append(paths, filepath.Join(root, "dangling", "nested", "internal.cfg"))
	}
	for _, path := range paths {
		lock, err := AcquireForFile(t.Context(), path, "ai-sync", time.Second)
		if err == nil || lock != nil || strings.Contains(err.Error(), root) {
			if lock != nil {
				lock.Release()
			}
			t.Fatalf("unsafe missing ancestor accepted or path exposed: %v", err)
		}
	}
}

func TestMissingParentSymlinkAliasSharesLockIdentity(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Skip("directory symlinks unavailable")
	}
	lock, err := AcquireForFile(t.Context(), filepath.Join(alias, "absent", "internal.cfg"), "ai-sync", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	_, err = AcquireForFile(t.Context(), filepath.Join(real, "absent", "internal.cfg"), "ai-sync", 15*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("missing-parent aliases acquired separate locks: %v", err)
	}
}

func TestLockFailuresFailClosed(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if lock, err := acquirePath(context.Background(), filepath.Join(blocked, "lock"), time.Second); err == nil || lock != nil || strings.Contains(err.Error(), root) {
		t.Fatalf("lock failure must not return a lock or expose a path: lock=%v err=%v", lock, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if lock, err := AcquireForFile(ctx, filepath.Join(root, "not-created", "config.cfg"), "config", 0); !errors.Is(err, context.Canceled) || lock != nil {
		t.Fatalf("canceled acquire: %v %v", lock, err)
	}
	if _, err := os.Stat(filepath.Join(root, "not-created")); !os.IsNotExist(err) {
		t.Fatalf("canceled acquire made directory: %v", err)
	}
}

func TestDanglingSymlinkNeverLocksUnresolvedAlias(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "alias.cfg")
	if err := os.Symlink(filepath.Join(dir, "missing.cfg"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	lock, err := AcquireForFile(context.Background(), link, "config", time.Second)
	if err == nil || lock != nil {
		if lock != nil {
			lock.Release()
		}
		t.Fatalf("dangling symlink accepted: %v", err)
	}
}

func TestHardlinkedTargetRejected(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.cfg")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias.cfg")
	if err := os.Link(target, alias); err != nil {
		t.Skipf("hardlinks unavailable: %v", err)
	}
	for _, path := range []string{target, alias} {
		lock, err := AcquireForFile(context.Background(), path, "config", time.Second)
		if err == nil || lock != nil {
			if lock != nil {
				lock.Release()
			}
			t.Fatalf("hardlinked target %s accepted: %v", path, err)
		}
	}
}

func TestMissingTargetBecomingHardlinkedIsRejected(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "new.cfg")
	lock, err := AcquireForFile(context.Background(), target, "config", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, filepath.Join(dir, "alias.cfg")); err != nil {
		t.Skipf("hardlinks unavailable: %v", err)
	}
	other, err := AcquireForFile(context.Background(), target, "config", time.Second)
	if other != nil {
		other.Release()
	}
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hardlinked target should fail before waiting for lock: %v", err)
	}
}

func TestSymlinkAliasToExistingTargetAndParent(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(realDir, "config.cfg")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	parentAlias := filepath.Join(dir, "parent")
	if err := os.Symlink(realDir, parentAlias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	fileAlias := filepath.Join(dir, "file.cfg")
	if err := os.Symlink(target, fileAlias); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireForFile(context.Background(), target, "config", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	for _, alias := range []string{filepath.Join(parentAlias, "config.cfg"), fileAlias} {
		other, err := AcquireForFile(context.Background(), alias, "config", 20*time.Millisecond)
		if other != nil {
			other.Release()
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("alias %s did not contend: %v", alias, err)
		}
	}
}

func TestPrivateRootCreatedWithRestrictedPermissions(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".clockoli", "locks")
	if err := ensureLockRoot(root); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatal("lock root is not a directory")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("lock root permissions = %o, want 0700", info.Mode().Perm())
	}
}

func TestInsecureLockRootRejected(t *testing.T) {
	for _, kind := range []string{"parent-symlink", "root-symlink", "parent-world-writable", "root-world-writable"} {
		t.Run(kind, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(kind, "world-writable") {
				t.Skip("Windows chmod does not change the directory DACL")
			}
			home := t.TempDir()
			parent := filepath.Join(home, ".clockoli")
			root := filepath.Join(parent, "locks")
			switch kind {
			case "parent-symlink":
				if err := os.Symlink(t.TempDir(), parent); err != nil {
					t.Skip(err)
				}
			case "root-symlink":
				if err := os.Mkdir(parent, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), root); err != nil {
					t.Skip(err)
				}
			case "parent-world-writable":
				if err := os.Mkdir(parent, 0o777); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(parent, 0o777); err != nil {
					t.Fatal(err)
				}
			case "root-world-writable":
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(root, 0o777); err != nil {
					t.Fatal(err)
				}
			}
			if err := ensureLockRoot(root); err == nil {
				t.Fatal("insecure lock root accepted")
			}
		})
	}
}

func TestTargetRetargetedDuringAcquisitionIsRejected(t *testing.T) {
	for _, initiallySymlink := range []bool{false, true} {
		t.Run(fmt.Sprint("initial-symlink=", initiallySymlink), func(t *testing.T) {
			dir := t.TempDir()
			oldTarget := filepath.Join(dir, "old.cfg")
			newTarget := filepath.Join(dir, "new.cfg")
			alias := filepath.Join(dir, "alias.cfg")
			for _, path := range []string{oldTarget, newTarget} {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(oldTarget, alias); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if !initiallySymlink {
				if err := os.Remove(alias); err != nil {
					t.Fatal(err)
				}
			}
			lock, err := acquireForFileWith(context.Background(), alias, "config", time.Second, func(ctx context.Context, path string, timeout time.Duration) (*Lock, error) {
				acquired, err := acquirePath(ctx, path, timeout)
				if err != nil {
					return nil, err
				}
				if initiallySymlink {
					if err := os.Remove(alias); err != nil {
						acquired.Release()
						t.Fatal(err)
					}
				}
				if err := os.Symlink(newTarget, alias); err != nil {
					acquired.Release()
					t.Fatal(err)
				}
				return acquired, nil
			})
			if lock != nil {
				lock.Release()
			}
			if err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("retargeted alias acquired a stale lock: %v", err)
			}
		})
	}
}
