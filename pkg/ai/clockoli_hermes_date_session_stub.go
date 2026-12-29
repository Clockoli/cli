//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package ai

import (
	"context"
	"errors"
	"time"
)

type LocalHermesSessionDateCursor struct {
	Phase            string  `json:"-"`
	Activity         float64 `json:"-"`
	SessionID        string  `json:"-"`
	MessageTimestamp float64 `json:"-"`
	MessageID        int64   `json:"-"`
}

func ReadLocalHermesSessionDatePage(_ context.Context, _ string, _, _ time.Time, after LocalHermesSessionDateCursor) ([]LocalHermesDateMessage, []LocalHermesSessionRow, LocalHermesSessionDateCursor, bool, error) {
	return nil, nil, after, false, errors.New("Hermes SQLite is not supported on this platform")
}

func ReadLocalHermesSessionDateRange(context.Context, string, time.Time, time.Time) ([]LocalHermesDateMessage, []LocalHermesSessionRow, bool, error) {
	return nil, nil, false, errors.New("Hermes SQLite is not supported on this platform")
}

func StreamHermesWindow(context.Context, string, time.Time, time.Time, bool, func([]LocalHermesDateMessage, []LocalHermesSessionRow) error) error {
	return errors.New("Hermes SQLite is not supported on this platform")
}
