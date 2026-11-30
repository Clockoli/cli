//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package activitystore

import (
	"context"
	"errors"
)

var ErrConflict = errors.New("activitystore: cursor conflict")
var ErrUninitialized = errors.New("activitystore: storage uninitialized")
var ErrUpgradeRequired = errors.New("activitystore: schema upgrade required")
var errUnsupported = errors.New("activitystore: SQLite unavailable on this platform")

type Options struct {
	ConfigDir string
	DBPath    string
}
type Store struct{}
type CursorState struct {
	Generation     int64
	Offset         int64
	Fingerprint    string
	Status         string
	SourceSize     int64
	SourceIdentity string
}
type Source struct {
	ID      string
	Harness string
	Type    string
	CursorState
}
type StoredSource struct {
	ID      string      `json:"-"`
	Harness string      `json:"-"`
	Type    string      `json:"-"`
	Cursor  CursorState `json:"-"`
}
type Session struct {
	ID        string
	StartedMS *int64
	EndedMS   *int64
	Status    string
}
type Turn struct {
	ID        string
	SessionID string
	StartedMS *int64
	EndedMS   *int64
	Status    string
}
type Observation struct {
	ID          string
	SessionID   string
	TurnID      string
	Kind        string
	Role        string
	TimestampMS int64
}
type UsageEvent struct {
	ID               string
	SessionID        string
	TurnID           string
	TimestampMS      int64 // Zero means no source timestamp; stored as SQL NULL. Negative is invalid.
	Semantics        string
	ScopeID          string
	ScopeKind        string
	Ordinal          int64
	InputTokens      *int64
	CachedTokens     *int64
	CacheWriteTokens *int64
	OutputTokens     *int64
	ReasoningTokens  *int64
}
type ScanOutcome struct {
	Status     string
	ErrorCount int64
	ErrorCode  string
}
type Summary struct {
	Sources      int64            `json:"sources"`
	Sessions     int64            `json:"sessions"`
	Turns        int64            `json:"turns"`
	Observations int64            `json:"observations"`
	UsageEvents  int64            `json:"usage_events"`
	Outcomes     []OutcomeSummary `json:"outcomes"`
	Complete     bool             `json:"complete"`
	Partial      bool             `json:"partial"`
	Unavailable  bool             `json:"unavailable"`
}
type OutcomeSummary struct {
	Harness      string `json:"harness"`
	Type         string `json:"type"`
	Status       string `json:"status"`
	SourceStatus string `json:"source_status"`
	Count        int64  `json:"count"`
	ErrorCount   int64  `json:"error_count"`
}
type Batch struct {
	Source       Source
	Expected     *CursorState
	Replace      bool
	Sessions     []Session
	Turns        []Turn
	Observations []Observation
	Usage        []UsageEvent
	Outcome      ScanOutcome
}

func Open(context.Context, Options) (*Store, error)         { return nil, errUnsupported }
func OpenExisting(context.Context, Options) (*Store, error) { return nil, errUnsupported }
func OpenExistingWritable(context.Context, Options) (*Store, error) {
	return nil, errUnsupported
}
func (*Store) Summary(context.Context) (Summary, error)        { return Summary{}, errUnsupported }
func (*Store) Close() error                                    { return errUnsupported }
func (*Store) ScopedID(string, ...string) string               { return "" }
func (*Store) SourceID(string, string, string) (string, error) { return "", errUnsupported }
func (*Store) StoredSources(context.Context, string) ([]StoredSource, error) {
	return nil, errUnsupported
}
func (*Store) Cursor(context.Context, string) (CursorState, bool, error) {
	return CursorState{}, false, errUnsupported
}
func (*Store) Apply(context.Context, Batch) error { return errUnsupported }

type StagedReplacement struct {
	SourceID string      `json:"-"`
	Base     CursorState `json:"-"`
	Cursor   CursorState `json:"-"`
	Revision int64       `json:"-"`
	Outcome  ScanOutcome `json:"-"`
	EOF      bool        `json:"-"`
}
type StageBatch struct {
	Base     CursorState
	Expected *StagedReplacement
	Batch    Batch
	EOF      bool
}

func (*Store) Stage(context.Context, string) (StagedReplacement, bool, error) {
	return StagedReplacement{}, false, errUnsupported
}
func (*Store) RestartStage(context.Context, StageBatch) error { return errUnsupported }
func (*Store) AdvanceStage(context.Context, StageBatch) error { return errUnsupported }
func (*Store) StageCounts(context.Context, StagedReplacement) (int, int, error) {
	return 0, 0, errUnsupported
}
func (*Store) PromoteStage(context.Context, StagedReplacement) error          { return errUnsupported }
func (*Store) ConfirmUnchangedStage(context.Context, StagedReplacement) error { return errUnsupported }
func (*Store) DiscardStage(context.Context, StagedReplacement) error          { return errUnsupported }
