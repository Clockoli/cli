//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package activitycollect

import (
	"context"
	"errors"
	"github.com/Clockoli/cli/internal/activitystore"
	"time"
)

func CollectLinkedHermes(context.Context, *activitystore.Store, string, time.Time, time.Time) error {
	return errors.New("unsupported SQLite reader")
}

func CollectLinkedCodex(context.Context, *activitystore.Store, string) error {
	return errors.New("unsupported SQLite reader")
}
