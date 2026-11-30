// Package processlock provides Clockoli-owned cross-process file locks.
package processlock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
)

// Lock is an exclusive process lock. Release may be called more than once.
type Lock struct {
	file *flock.Flock
	once sync.Once
}

// Release unlocks the OS handle. An unexpected unlock failure is fatal rather
// than silently allowing subsequent work to assume mutual exclusion.
func (l *Lock) Release() {
	l.once.Do(func() {
		if err := l.file.Unlock(); err != nil {
			panic("failed releasing Clockoli process lock")
		}
	})
}

// AcquireForFile locks a canonical target in a private OS-account lock root.
// The identity depends on the file, not HOME, XDG_CONFIG_HOME or the spelling
// of a symlink. Zero timeout waits until ctx is done; negative timeouts are
// rejected. Lockfiles are never removed (unlinking risks inode split).
func AcquireForFile(ctx context.Context, target, scope string, timeout time.Duration) (*Lock, error) {
	return acquireForFileWith(ctx, target, scope, timeout, acquirePath)
}

// The acquisition seam lets tests deterministically change a target while
// its OS lock is being acquired, without modifying production lock behavior.
func acquireForFileWith(ctx context.Context, target, scope string, timeout time.Duration, acquire func(context.Context, string, time.Duration) (*Lock, error)) (*Lock, error) {
	if err := validate(ctx, scope, timeout); err != nil {
		return nil, err
	}
	canonical, err := canonicalTargetPath(target)
	if err != nil {
		return nil, err
	}
	if err := checkTargetLinks(canonical); err != nil {
		return nil, err
	}
	identity := lockIdentity(canonical)
	hash := sha256.Sum256([]byte(identity))
	name := ".clockoli-" + scope + "-" + hex.EncodeToString(hash[:16]) + ".lock"
	root, err := userLockRoot()
	if err != nil {
		return nil, err
	}
	if err := ensureLockRoot(root); err != nil {
		return nil, err
	}
	lock, err := acquire(ctx, filepath.Join(root, name), timeout)
	if err != nil {
		return nil, err
	}
	// The pathname can change while the OS lock is being acquired. A lock for
	// the old identity must never authorize access to a new target.
	current, err := canonicalTargetPath(target)
	if err != nil || lockIdentity(current) != identity {
		lock.Release()
		return nil, errors.New("lock target changed during acquisition")
	}
	if err := checkTargetLinks(current); err != nil {
		lock.Release()
		return nil, err
	}
	return lock, nil
}

func lockIdentity(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func canonicalTargetPath(target string) (string, error) {
	if target == "" {
		return "", errors.New("missing lock target")
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", errors.New("failed resolving lock target")
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if os.IsNotExist(err) {
		// Derive a future-file identity from the nearest existing directory.
		// Missing parents are allowed, but a dangling link or a regular-file
		// ancestor cannot be treated as an absent directory.
		if _, finalErr := os.Lstat(abs); !os.IsNotExist(finalErr) {
			return "", errors.New("failed resolving lock target")
		}
		parent := filepath.Dir(abs)
		for {
			resolved, parentErr := filepath.EvalSymlinks(parent)
			if parentErr == nil {
				info, statErr := os.Stat(resolved)
				if statErr != nil || !info.IsDir() {
					return "", errors.New("failed resolving lock directory")
				}
				relative, relErr := filepath.Rel(parent, abs)
				if relErr != nil {
					return "", errors.New("failed resolving lock directory")
				}
				canonical = filepath.Join(resolved, relative)
				break
			}
			if !os.IsNotExist(parentErr) {
				return "", errors.New("failed resolving lock directory")
			}
			if _, lstatErr := os.Lstat(parent); !os.IsNotExist(lstatErr) {
				return "", errors.New("failed resolving lock directory")
			}
			next := filepath.Dir(parent)
			if next == parent {
				return "", errors.New("failed resolving lock directory")
			}
			parent = next
		}
	} else if err != nil {
		return "", errors.New("failed resolving lock target")
	}
	return canonical, nil
}

func userLockRoot() (string, error) {
	var account *user.User
	var err error
	if runtime.GOOS == "windows" {
		account, err = user.Current()
	} else {
		account, err = user.LookupId(strconv.Itoa(os.Getuid()))
	}
	if err != nil || account == nil || account.HomeDir == "" || !filepath.IsAbs(account.HomeDir) {
		return "", errors.New("failed determining OS account lock home")
	}
	return filepath.Join(account.HomeDir, ".clockoli", "locks"), nil
}

func validate(ctx context.Context, name string, timeout time.Duration) error {
	if ctx == nil {
		return errors.New("missing lock context")
	}
	if timeout < 0 {
		return errors.New("negative lock timeout")
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\\`) || filepath.Base(name) != name {
		return errors.New("invalid lock name")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func acquirePath(ctx context.Context, path string, timeout time.Duration) (*Lock, error) {
	waitCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	file := flock.New(path)
	ok, err := file.TryLockContext(waitCtx, time.Millisecond)
	if err != nil {
		if cause := waitCtx.Err(); cause != nil {
			return nil, cause
		}
		// OS errors may include the lock path; do not expose it in logs.
		return nil, errors.New("failed acquiring Clockoli lock")
	}
	if !ok {
		return nil, errors.New("failed acquiring Clockoli lock")
	}
	return &Lock{file: file}, nil
}
