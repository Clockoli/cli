//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package ai

import (
	"context"
	"errors"
)

// LocalHermesDirectText is unavailable when the local SQLite reader is not built.
type LocalHermesDirectText struct {
	ID               int64  `json:"-"`
	SessionID        string `json:"-"`
	MessageUID       string `json:"-"`
	Classification   string `json:"classification"`
	IndependentHuman bool   `json:"independentHuman"`
	Snippet          string `json:"-"`
}

var ErrHermesDirectTextBudget = errors.New("Hermes direct text unavailable: snapshot budget exceeded")

func ReadLocalHermesDirectText(context.Context, string, ...string) ([]LocalHermesDirectText, error) {
	return nil, errors.New("Hermes direct text unavailable on this platform")
}

func ReadLocalHermesDirectTextCurated(context.Context, string, map[int64]bool, ...string) ([]LocalHermesDirectText, error) {
	return nil, errors.New("Hermes direct text unavailable on this platform")
}
