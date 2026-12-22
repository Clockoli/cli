//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package activitystore

import "context"

// Keep the CLI surface available on platforms without the bundled SQLite
// driver; every operation reports the same explicit unsupported error.
type TimeEntryInput struct {
	RecordID, TaskKind, TaskID, TaskURL, Repository, UpdatedAt string
	StartMS, EndMS                                             int64
}
type TimeImportResult struct {
	Added    int64 `json:"added"`
	Changed  int64 `json:"changed"`
	Deleted  int64 `json:"deleted"`
	Revision int64 `json:"revision"`
	Complete bool  `json:"complete"`
}
type TimeMatchResult struct {
	Processed int64 `json:"processed"`
	Remaining int64 `json:"remaining"`
	Partial   bool  `json:"partial"`
}
type TimeCandidate struct {
	TaskID     string `json:"task_id"`
	Method     string `json:"method"`
	Confidence string `json:"confidence"`
}
type TimeDecisionHistory struct {
	PreviousTaskID string `json:"previous_task_id,omitempty"`
	TaskID         string `json:"task_id"`
	Action         string `json:"action"`
	UpdatedMS      int64  `json:"updated_ms"`
}
type TimeExplanation struct {
	ObservationID    string                `json:"observation_id"`
	TimestampMS      int64                 `json:"timestamp_ms"`
	Status           string                `json:"status"`
	TaskID           string                `json:"task_id,omitempty"`
	Candidates       []TimeCandidate       `json:"candidates"`
	DecisionHistory  []TimeDecisionHistory `json:"decision_history"`
	HistoryTruncated bool                  `json:"history_truncated"`
}
type TimeDecisionBrief struct {
	ObservationID  string `json:"observation_id"`
	TimestampMS    int64  `json:"timestamp_ms"`
	Status         string `json:"status"`
	CandidateCount int64  `json:"candidate_count"`
}
type TimeDecisionPage struct {
	Items       []TimeDecisionBrief `json:"items"`
	HasMore     bool                `json:"has_more"`
	NextAfterMS int64               `json:"next_after_ms"`
	NextAfterID string              `json:"next_after_id"`
}
type TimeHarnessReport struct {
	Harness      string `json:"harness"`
	Observations int64  `json:"observations"`
	Assigned     int64  `json:"assigned"`
}
type TimeReport struct {
	HumanTimeMS                 int64               `json:"human_time_ms"`
	Harnesses                   []TimeHarnessReport `json:"harnesses"`
	SourceOutcomes              []OutcomeSummary    `json:"source_outcomes"`
	ScopeCount                  int64               `json:"time_scopes"`
	IncompleteScopeCount        int64               `json:"last_import_partial_scopes"`
	PendingRanges               int64               `json:"pending_ranges"`
	SourceUnavailable           bool                `json:"source_unavailable"`
	PerIssueTokenUsageAvailable bool                `json:"per_issue_token_usage_available"`
	Partial                     bool                `json:"partial"`
}

func (*Store) ImportTime(context.Context, string, string, string, []TimeEntryInput, bool) (TimeImportResult, error) {
	return TimeImportResult{}, errUnsupported
}
func (*Store) ReconcileTime(context.Context, int64, int64, int) (TimeMatchResult, error) {
	return TimeMatchResult{}, errUnsupported
}
func (*Store) TimeReport(context.Context, int64, int64) (TimeReport, error) {
	return TimeReport{}, errUnsupported
}
func (*Store) ListTimeDecisions(context.Context, int64, int64, int, int64, string) (TimeDecisionPage, error) {
	return TimeDecisionPage{}, errUnsupported
}
func (*Store) ExplainTime(context.Context, string) (TimeExplanation, error) {
	return TimeExplanation{}, errUnsupported
}
func (*Store) DecideTime(context.Context, string, string, string) error { return errUnsupported }
func (*Store) TimeSourceEvidenceNeeded(context.Context, string, int64, int64) (bool, error) {
	return false, errUnsupported
}
func (*Store) UpsertTimeSourceEvidence(context.Context, string, string, *CursorState, int64, string, string) error {
	return errUnsupported
}

type WorkSample struct {
	Basis                                                          string
	Scope, Agent                                                   string
	Request, TokenEvents, TokenTotals                              int
	Tasks                                                          []string
	At, End                                                        int64
	Duration, Input, Cached, CacheWrite, Output, Reasoning, Tokens *int64
	Operation                                                      bool
}

func (*Store) WorkSamples(context.Context, string, int64, int64) ([]*WorkSample, error) {
	return nil, errUnsupported
}

func (*Store) VerifiedPredecessor(context.Context, string, string, string, string, string, string, int64, bool) bool {
	return false
}

func (*TimeReport) ApplyHumanSnapshot(map[string]int64) {}

func (*Store) GitPublicationWork(context.Context, string, int64) (PublicationWork, error) {
	return PublicationWork{}, ErrUninitialized
}

func (*Store) GitWorkRevision(context.Context) (string, error) { return "", ErrUninitialized }
