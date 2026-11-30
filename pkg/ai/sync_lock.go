package ai

import (
	"context"
	"errors"
	"fmt"

	"time"

	"github.com/Clockoli/cli/internal/processlock"
	"github.com/Clockoli/cli/pkg/ini"
	"github.com/spf13/viper"
)

const (
	syncLockNamePrefix = "ai-sync"

	// SyncLockTimeout is intentionally short so editor-triggered heartbeats do
	// not stall when another wakatime-cli process is already syncing AI logs.
	SyncLockTimeout = 100 * time.Millisecond
)

// AcquireSyncLock acquires the process-wide AI sync mutex.
func AcquireSyncLock(ctx context.Context, v *viper.Viper, timeout time.Duration) (*processlock.Lock, error) {
	if v == nil {
		return nil, fmt.Errorf("missing viper instance")
	}

	internalFilepath, err := ini.InternalFilePath(ctx, v)
	if err != nil {
		return nil, fmt.Errorf("failed to load internal config path for ai sync lock: %w", err)
	}

	return processlock.AcquireForFile(ctx, internalFilepath, syncLockNamePrefix, timeout)
}

// IsSyncLockBusy reports whether lock acquisition failed because another
// process is already syncing AI activity.
func IsSyncLockBusy(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}
