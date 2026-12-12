//go:build netbsd || dragonfly || (freebsd && !(amd64 || arm64)) || (openbsd && !(amd64 || arm64))

package ai

import (
	"context"
	"errors"
	"time"
)

// OpenCode contains params for detecting heartbeats from OpenCode session logs.
type OpenCode ParserConfig

// Parse is a no-op on unsupported BSD targets because the OpenCode SQLite reader is not built there.
func (OpenCode) Parse(context.Context) (Heartbeats, error) {
	return Heartbeats{}, nil
}

// Name returns its id.
func (OpenCode) Name() string {
	return "OpenCode"
}

// openCodeDataRoots fails closed for the legacy file discovery adapter too.
func openCodeDataRoots(context.Context) ([]string, error) {
	return nil, errors.New("OpenCode source discovery unsupported on this platform")
}

// LocalOpenCodeSQLiteSources must not report an exhaustive empty scan: callers
// use a nil error to mark previously collected sources missing.
func LocalOpenCodeSQLiteSources(context.Context) ([]LocalActivitySource, error) {
	return nil, errors.New("OpenCode SQLite source discovery unsupported on this platform")
}

// ReadLocalOpenCodeSQLite never opens or reconciles a database on these targets.
func ReadLocalOpenCodeSQLite(context.Context, LocalActivitySource) (LocalActivityRead, error) {
	return LocalActivityRead{}, errors.New("OpenCode SQLite reader unsupported on this platform")
}

// OpenCodeDirectUserKey is an unavailable native-message join on this target.
type OpenCodeDirectUserKey struct {
	SessionID string
	MessageID string
	Ordinal   int64
}

// OpenCodeDirectUserRead is never populated on unsupported platforms.
type OpenCodeDirectUserRead struct {
	Started map[string]int64                 `json:"-"`
	Read    LocalActivityRead                `json:"-"`
	Text    map[OpenCodeDirectUserKey]string `json:"-"`
}

// ReadLocalOpenCodeSQLiteDirectUserText fails closed without the validated reader.
func ReadLocalOpenCodeSQLiteDirectUserText(context.Context, LocalActivitySource) (OpenCodeDirectUserRead, error) {
	return OpenCodeDirectUserRead{}, errors.New("OpenCode SQLite reader unsupported on this platform")
}

func ReadLocalOpenCodeWindow(context.Context, LocalActivitySource, time.Time, time.Time, bool, func([]LocalActivityRecord) error) (OpenCodeDirectUserRead, error) {
	return OpenCodeDirectUserRead{}, errors.New("OpenCode SQLite reader unsupported on this platform")
}
