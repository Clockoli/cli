package ai

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestSyncLocksDistinctConfigsAndBusyClassification(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	first := viper.New()
	first.Set("internal-config", filepath.Join(home, "first.cfg"))
	second := viper.New()
	second.Set("internal-config", filepath.Join(home, "second.cfg"))
	firstLock, err := AcquireSyncLock(t.Context(), first, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer firstLock.Release()
	secondLock, err := AcquireSyncLock(t.Context(), second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	secondLock.Release()
	locks, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, lock := range locks {
		if strings.HasPrefix(lock.Name(), ".clockoli-ai-sync-") {
			t.Fatalf("target directory dirtied by lockfile: %s", lock.Name())
		}
	}
	_, err = AcquireSyncLock(t.Context(), first, 15*time.Millisecond)
	if !IsSyncLockBusy(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want busy timeout: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = AcquireSyncLock(ctx, first, 0)
	if !IsSyncLockBusy(err) || !errors.Is(err, context.Canceled) {
		t.Fatalf("want busy cancellation: %v", err)
	}
	if IsSyncLockBusy(errors.New("disk error")) {
		t.Fatal("disk error misclassified as busy")
	}
}

func TestSyncLockFreshConfigDirectoryDoesNotSkipOrCreateIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	parent := filepath.Join(home, "fresh", "nested")
	v := viper.New()
	v.Set("internal-config", filepath.Join(parent, "internal.cfg"))
	lock, err := AcquireSyncLock(t.Context(), v, time.Second)
	if err != nil {
		t.Fatalf("fresh config directory prevented AI sync: %v", err)
	}
	defer lock.Release()
	if _, err := os.Lstat(filepath.Join(home, "fresh")); !os.IsNotExist(err) {
		t.Fatal("acquiring an AI sync lock created a config directory")
	}
}
