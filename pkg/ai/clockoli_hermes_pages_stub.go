//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package ai

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrLocalHermesSnapshotChanged = errors.New("Hermes main file changed during snapshot")

type LocalHermesRow struct {
	ID         int64
	SessionID  string
	Role       string
	Timestamp  time.Time
	MessageUID string
}

type LocalHermesSessionRow struct {
	ID               string
	StartedAt        sql.NullFloat64
	EndedAt          sql.NullFloat64
	LastActivityAt   sql.NullFloat64
	InputTokens      sql.NullInt64
	CacheWriteTokens sql.NullInt64
	CacheReadTokens  sql.NullInt64
	OutputTokens     sql.NullInt64
	ReasoningTokens  sql.NullInt64
	Title            sql.NullString `json:"-"`
	CWD              sql.NullString `json:"-"`
	GitRepoRoot      sql.NullString `json:"-"`
	GitBranch        sql.NullString `json:"-"`
	CreatedSource    sql.NullString `json:"-"`
	ParentSessionID  sql.NullString `json:"-"`
}

type LocalHermesSnapshotInfo struct {
	SourceSize     int64
	SourceIdentity string
	PhysicalStamp  string
}

type LocalHermesDateMessage struct {
	LocalHermesRow
	ContentDigest     string `json:"-"`
	UserContent       string `json:"-"`
	DisplayKind       sql.NullString
	CompressedSummary sql.NullInt64
	Deleted           bool
}

func StreamLocalHermesDateRange(_ context.Context, _ string, _, _ time.Time, _ []int64, _ func([]LocalHermesDateMessage) error, _ func([]LocalHermesSessionRow) error) error {
	return errors.New("Hermes SQLite is not supported on this platform")
}

func ProbeLocalHermesPhysicalSnapshot(context.Context, string) (string, error) {
	return "", errors.New("Hermes SQLite is not supported on this platform")
}

func StreamLocalHermesSnapshotWithInfo(_ context.Context, _ string, _ func(LocalHermesSnapshotInfo) error, _ func([]LocalHermesRow) error, _ func([]LocalHermesSessionRow) error) error {
	return errors.New("Hermes SQLite is not supported on this platform")
}

func StreamLocalHermesSnapshot(_ context.Context, _ string, _ func([]LocalHermesRow) error, _ func([]LocalHermesSessionRow) error) error {
	return errors.New("Hermes SQLite is not supported on this platform")
}

func ReadLocalHermesMessagePage(_ context.Context, _ string, afterID, upperBound int64, _ int) ([]LocalHermesRow, int64, int64, bool, error) {
	return nil, afterID, upperBound, false, errors.New("Hermes SQLite is not supported on this platform")
}

func ReadLocalHermesSessionPage(_ context.Context, _, afterID, upperBound string, _ int) ([]LocalHermesSessionRow, string, string, bool, error) {
	return nil, afterID, upperBound, false, errors.New("Hermes SQLite is not supported on this platform")
}
