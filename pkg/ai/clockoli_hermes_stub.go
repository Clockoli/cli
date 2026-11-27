//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package ai

import (
	"context"
	"errors"
	"time"
)

type LocalHermesMessage struct {
	ID        string
	SessionID string
	Role      string
	Timestamp time.Time
}

func LocalHermesMessages(context.Context, time.Time) ([]LocalHermesMessage, error) {
	return nil, errors.New("Hermes SQLite is not supported on this platform")
}
