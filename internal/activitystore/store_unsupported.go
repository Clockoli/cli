//go:build (freebsd && !amd64 && !arm64) || (openbsd && !amd64 && !arm64) || netbsd || dragonfly

package activitystore

import (
	"context"
	"errors"

	"github.com/Clockoli/cli/internal/chatexport/model"
	"github.com/Clockoli/cli/internal/clockolitime"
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

func (*Store) VerifiedSourceVersion(context.Context, string, CursorState, string) (bool, error) {
	return false, errUnsupported
}
func (*Store) RecordVerifiedSourceVersion(context.Context, string, CursorState, string) error {
	return errUnsupported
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
	PrimaryModel  string `json:"primary_model,omitempty"`
	NodeID        string `json:"node_id,omitempty"`
	CompletedMS   int64  `json:"completed_ms,omitempty"`
	RequestDigest string // Optional keyed native instruction proof for window reconciliation.
	ID            string
	SessionID     string
	TurnID        string
	Kind          string
	Role          string
	TimestampMS   int64
}
type UsageEvent struct {
	Model            string `json:"model,omitempty"`
	NativeTotal      *int64 `json:"native_total,omitempty"`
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

type TimeImportScope struct {
	Destination            string
	StorageLogin           string
	ActorKind              string
	ActorID                string
	CompleteIndexValidated bool
}
type TimeInvalidation struct {
	ID             int64
	ScopeID        string
	StartMS, EndMS int64
}

func (*Store) ImportClockoliSnapshot(context.Context, TimeImportScope, clockolitime.AttributionSnapshot) error {
	return errUnsupported
}
func (*Store) ListTimeInvalidations(context.Context, int) ([]TimeInvalidation, error) {
	return nil, errUnsupported
}
func (*Store) AckTimeInvalidations(context.Context, []int64) error { return errUnsupported }

type ReconciliationDecision struct {
	ID, EvidenceID, ContextID, TaskID, CandidateID, CandidateSetID string      `json:"-"`
	ModelID, PromptVersion, AlgorithmVersion                       string      `json:"-"`
	TaskRevision                                                   int64       `json:"-"`
	ScopeID                                                        string      `json:"-"`
	ScopeRevision                                                  int64       `json:"-"`
	SourceID                                                       string      `json:"-"`
	SourceCursor                                                   CursorState `json:"-"`
	Category                                                       string      `json:"category"`
	Outcome                                                        string      `json:"outcome"`
	SemanticState                                                  string      `json:"semantic_state,omitempty"`
	InvocationID                                                   string      `json:"-"`
	InvocationContextID                                            string      `json:"-"`
	OverrideContextID, OverrideChoiceID                            string      `json:"-"`
	Links                                                          []string    `json:"-"`
}
type ReconciliationObservation struct {
	ID           string      `json:"-"`
	TimestampMS  int64       `json:"-"`
	SourceID     string      `json:"-"`
	SourceCursor CursorState `json:"-"`
	Role, Kind   string      `json:"-"`
}
type ReconciliationTimeEntry struct {
	ID, TaskID     string `json:"-"`
	StartMS, EndMS int64  `json:"-"`
}
type ReconciliationCandidateSet struct {
	ReviewDigest, LocalDisposition                                string                   `json:"-"`
	ReviewedMS                                                    int64                    `json:"-"`
	ScopeID, EvidenceID, AlgorithmVersion, ModelID, PromptVersion string                   `json:"-"`
	ExpectedVersion                                               int64                    `json:"-"`
	CandidateSetID, ContextID, CaseContextID, SourceID            string                   `json:"-"`
	InstructionDigest                                             string                   `json:"-"`
	SourceCursor                                                  CursorState              `json:"-"`
	ScopeRevision                                                 int64                    `json:"-"`
	SemanticState                                                 string                   `json:"-"`
	Activate                                                      bool                     `json:"-"`
	ActiveFromAlgorithm, ActiveFromModel, ActiveFromPrompt        string                   `json:"-"`
	Decisions                                                     []ReconciliationDecision `json:"-"`
}
type ReconciliationCaseSnapshot struct {
	ReviewDigest, LocalDisposition string `json:"-"`
	ReviewedMS                     int64  `json:"-"`
	Version                        int64  `json:"-"`
	ContextID                      string `json:"-"`
	PacketContextID                string `json:"-"`
	InstructionDigest              string `json:"-"`
	State                          string `json:"-"`
	Retired                        bool   `json:"-"`
	MissingDecisions               bool   `json:"-"`
}
type ReconciliationActiveEngine struct {
	Algorithm, Model, Prompt string `json:"-"`
}

func (*Store) ReadReconciliationActiveEngine(context.Context, string, string) (ReconciliationActiveEngine, bool, error) {
	return ReconciliationActiveEngine{}, false, errUnsupported
}

type ReconciliationCursor struct {
	ScopeID       string `json:"-"`
	ScopeRevision int64  `json:"-"`
	TimestampMS   int64  `json:"-"`
	EvidenceID    string `json:"-"`
}

func (*Store) AutomaticCompletion(context.Context, string) (bool, error) {
	return false, errUnsupported
}
func (*Store) CommitAutomaticCompletion(context.Context, string) error { return errUnsupported }

func (*Store) ReadReconciliationCursor(context.Context, string) (ReconciliationCursor, bool, error) {
	return ReconciliationCursor{}, false, errUnsupported
}
func (*Store) AdvanceReconciliationCursor(context.Context, *ReconciliationCursor, ReconciliationCursor) error {
	return errUnsupported
}

func (*Store) SaveReconciliationDecision(context.Context, ReconciliationDecision, int64) error {
	return errUnsupported
}
func (*Store) PublishReconciliationBatch(context.Context, string, []ReconciliationDecision, int64) error {
	return errUnsupported
}
func (*Store) PublishReconciliationCandidateSet(context.Context, ReconciliationCandidateSet) error {
	return errUnsupported
}
func (*Store) PublishReconciliationCandidateSets(context.Context, []ReconciliationCandidateSet) error {
	return errUnsupported
}
func (*Store) PublishReconciliationCandidateSetsPreservingManual(context.Context, []ReconciliationCandidateSet) (int, error) {
	return 0, errUnsupported
}
func (*Store) ReconciliationManualProtected(context.Context, string, string) (bool, error) {
	return false, errUnsupported
}
func (*Store) ReconciliationCandidateSetVersion(context.Context, ReconciliationCandidateSet) (int64, error) {
	return 0, errUnsupported
}
func (*Store) RecordReconciliationReviewAttempt(context.Context, string, string, string, int64, int64) error {
	return errUnsupported
}

func (*Store) ReconciliationCaseCandidates(context.Context, string, string, string, string, string, int64) (map[string]bool, error) {
	return nil, errUnsupported
}

func (*Store) ReadReconciliationCaseSnapshot(context.Context, string, string, string, string, string) (ReconciliationCaseSnapshot, bool, error) {
	return ReconciliationCaseSnapshot{}, false, errUnsupported
}

type ReconciliationPublication struct {
	EvidenceID string `json:"-"`
	Version    int64  `json:"-"`
}

func (*Store) ListCurrentReconciliationPublications(context.Context, string, string, string, string, string) ([]ReconciliationPublication, error) {
	return nil, errUnsupported
}
func (*Store) ReconciliationInvocationContext(ReconciliationDecision) string { return "" }
func (*Store) ListReconciliationDecisions(context.Context, string, int) ([]ReconciliationDecision, bool, error) {
	return nil, false, errUnsupported
}
func (*Store) TimeScopeRevision(context.Context, string) (int64, bool, error) {
	return 0, false, errUnsupported
}
func (*Store) AckReconciledTimeInvalidations(context.Context, string, int64, string, CursorState) error {
	return errUnsupported
}
func (*Store) SourceMatchingFingerprint(context.Context, string, CursorState) (string, error) {
	return "", errUnsupported
}
func (*Store) ListReconciliationObservations(context.Context, int64, string, int) ([]ReconciliationObservation, error) {
	return nil, errUnsupported
}
func (*Store) ReconciliationObservationByID(context.Context, string) (ReconciliationObservation, bool, error) {
	return ReconciliationObservation{}, false, errUnsupported
}
func (*Store) ReconciliationDecision(context.Context, ReconciliationDecision) (ReconciliationDecision, bool, error) {
	return ReconciliationDecision{}, false, errUnsupported
}
func (*Store) ReconciliationEvidence(context.Context, string, int64, int64, int) ([]ReconciliationObservation, []ReconciliationTimeEntry, error) {
	return nil, nil, errUnsupported
}
func (*Store) ReconciliationIntervals(context.Context, string, int64, int) ([]ReconciliationTimeEntry, error) {
	return nil, errUnsupported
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

type IndexedActivity struct {
	ID   string `json:"id"`
	Text string `json:"-"`
}
type RankedActivityHit struct {
	IndexedActivity
	Rank  int
	Score float64
	Exact bool
}
type AttributionTask struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Text     string `json:"-"`
}
type RankedTaskHit struct {
	AttributionTask
	Rank  int
	Score float64
	Exact bool
}
type AttributionSegment struct {
	ID           string `json:"id"`
	SourceID     string `json:"source_id"`
	StartMS      int64  `json:"start_ms"`
	EndMS        int64  `json:"end_ms"`
	TaskID       string `json:"task_id"`
	TaskRevision int64  `json:"task_revision"`
}
type AttributionPrediction struct {
	ContextID     string `json:"context_id"`
	CandidateID   string `json:"candidate_id"`
	ModelID       string `json:"model_id"`
	PromptVersion string `json:"prompt_version"`
	TaskRevision  int64  `json:"task_revision"`
	ChoiceID      string `json:"choice_id"`
	Manual        bool   `json:"manual"`
}
type AttributionInvocation struct {
	ID            string
	ContextID     string
	ModelID       string
	PromptVersion string
	InputTokens   int64
	OutputTokens  int64
	Predictions   []AttributionPrediction
}

func (*Store) ReplaceIndexedActivities(context.Context, string, CursorState, []IndexedActivity) error {
	return errUnsupported
}
func (*Store) ListActivities(context.Context, int) ([]IndexedActivity, error) {
	return nil, errUnsupported
}
func (*Store) SearchActivities(context.Context, string, int) ([]IndexedActivity, error) {
	return nil, errUnsupported
}
func (*Store) SearchRankedActivities(context.Context, string, int, []string) ([]RankedActivityHit, bool, error) {
	return nil, false, errUnsupported
}
func (*Store) UpsertAttributionTask(context.Context, AttributionTask, int64) (int64, error) {
	return 0, errUnsupported
}
func (*Store) AttributionTaskRevision(context.Context, string) (int64, bool, error) {
	return 0, false, errUnsupported
}
func (*Store) ListAttributionTasks(context.Context, int) ([]AttributionTask, error) {
	return nil, errUnsupported
}
func (*Store) SearchAttributionTasks(context.Context, string, int) ([]AttributionTask, error) {
	return nil, errUnsupported
}
func (*Store) SearchRankedAttributionTasks(context.Context, string, int, []string) ([]RankedTaskHit, bool, error) {
	return nil, false, errUnsupported
}
func (*Store) SearchRankedAttributionTasksEligible(context.Context, string, int, []string) ([]RankedTaskHit, bool, error) {
	return nil, false, errUnsupported
}
func (*Store) ReplaceAttributionSegments(context.Context, string, CursorState, []AttributionSegment) error {
	return errUnsupported
}
func (*Store) ListAttributionSegments(context.Context, int) ([]AttributionSegment, error) {
	return nil, errUnsupported
}

type AttributionBatch struct {
	ID, ContextID, ModelID, PromptVersion string
	InputTokens, OutputTokens             int64
	Cases                                 []AttributionBatchCase
}
type AttributionBatchCase struct {
	ID     string
	Offers []AttributionBatchOffer
}
type AttributionBatchOffer struct {
	TaskID       string
	TaskRevision int64
	ChoiceID     string
}

func (*Store) SaveAttributionBatch(context.Context, AttributionBatch) error { return errUnsupported }
func (*Store) SaveAttributionUsage(context.Context, AttributionBatch) error { return errUnsupported }
func (*Store) ReadAttributionBatch(context.Context, AttributionBatch) (AttributionBatch, bool, error) {
	return AttributionBatch{}, false, errUnsupported
}
func (*Store) SaveAttributionInvocation(context.Context, AttributionInvocation) error {
	return errUnsupported
}
func (*Store) ReconciliationInvocation(context.Context, string, string, string, []AttributionPrediction) (AttributionInvocation, bool, error) {
	return AttributionInvocation{}, false, errUnsupported
}
func (*Store) SetAttributionOverride(context.Context, string, string) error { return errUnsupported }
func (*Store) SetAttributionCandidateOverride(context.Context, string, string, string) error {
	return errUnsupported
}
func (*Store) ClearAttributionOverride(context.Context, string) error { return errUnsupported }
func (*Store) ClearAttributionCandidateOverride(context.Context, string, string) error {
	return errUnsupported
}
func (*Store) AttributionDecision(context.Context, AttributionPrediction) (AttributionPrediction, bool, error) {
	return AttributionPrediction{}, false, errUnsupported
}
func (*Store) AttributionUsageTotal(context.Context) (int64, error) { return 0, errUnsupported }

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
func (*Store) PreserveHermesDateHistory(context.Context, StagedReplacement, int64, int64) (StagedReplacement, error) {
	return StagedReplacement{}, errUnsupported
}

var ErrHistoryBudget = errors.New("activitystore: history budget exceeded")

func (*Store) PromoteStage(context.Context, StagedReplacement) error          { return errUnsupported }
func (*Store) ConfirmUnchangedStage(context.Context, StagedReplacement) error { return errUnsupported }
func (*Store) DiscardStage(context.Context, StagedReplacement) error          { return errUnsupported }

func (*Store) PromoteWindow(context.Context, StagedReplacement, int64, int64) error {
	return errUnsupported
}

func (*Store) NeedsWindowProofs(context.Context, string, int64, int64) (bool, error) {
	return false, errUnsupported
}
func (*Store) ApplyVerifiedCodexAppend(context.Context, Batch) error { return errUnsupported }
func (*Store) ApplyVerifiedJSONLAppend(context.Context, Batch) error { return errUnsupported }
func (*Store) ReadOriginalInvocation(context.Context, AttributionBatch) (AttributionBatch, bool, error) {
	return AttributionBatch{}, false, errUnsupported
}
func (*Store) NormalizeRepeatedTask(context.Context, string, int64, string, string) error {
	return errUnsupported
}
func (*Store) ReplayOwner(context.Context, ReconciliationCandidateSet) (int64, string, bool) {
	return 0, "", false
}
func (*Store) EnrichClaudeOutput(context.Context, string, CursorState, []UsageEvent) error {
	return errUnsupported
}

type ChatGPTImportResult struct{ Added, Updated, Repeated, Skipped, Unsupported, UnknownTime, Branches int }
type ChatGPTStoredMessage struct {
	Evidence, Conversation, Role, Text, Title string
	TimestampMS, Ordinal                      int64
	TimeKnown, Selected                       bool
}
type ChatGPTLinkReport struct {
	Evidence                  string `json:"evidence"`
	Task                      string `json:"task"`
	Title                     string `json:"title,omitempty"`
	State                     string `json:"state"`
	ExecutionMS, NativeTokens *int64
}

func (*Store) ImportChatGPTConversation(context.Context, string, model.Conversation, bool) (ChatGPTImportResult, error) {
	return ChatGPTImportResult{}, errUnsupported
}
func (*Store) ImportChatConversation(context.Context, string, string, model.Conversation, bool) (ChatGPTImportResult, error) {
	return ChatGPTImportResult{}, errUnsupported
}
func (*Store) ChatExportEvidence(string, string, string, model.Message) (string, string) {
	return "", ""
}
func (*Store) ChatMessages(context.Context, string, string) ([]ChatGPTStoredMessage, error) {
	return nil, errUnsupported
}
func (*Store) ChatMessagesWindow(context.Context, string, string, int64, int64) ([]ChatGPTStoredMessage, int, error) {
	return nil, 0, errUnsupported
}
func (*Store) ChatLinks(context.Context, string, string, string) ([]ChatGPTLinkReport, error) {
	return nil, errUnsupported
}
func (*Store) ChatGPTMessages(context.Context, string) ([]ChatGPTStoredMessage, error) {
	return nil, errUnsupported
}
func (*Store) ChatGPTMessagesWindow(context.Context, string, int64, int64) ([]ChatGPTStoredMessage, int, error) {
	return nil, 0, errUnsupported
}
func (*Store) ChatGPTLinks(context.Context, string, string) ([]ChatGPTLinkReport, error) {
	return nil, errUnsupported
}

func (*Store) CodexSessionSources(context.Context, string) ([]StoredSource, error) {
	return nil, errUnsupported
}
func (*Store) RebindVerifiedClaude(context.Context, string, CursorState, string) error {
	return errUnsupported
}
func (*Store) RebindVerifiedCodex(context.Context, string, string, CursorState, string, bool) error {
	return errUnsupported
}
func (*Store) SourcePathID(string, string, string) (string, error) { return "", errUnsupported }

func (*Store) LinkedJSONLSources(context.Context, string) (map[string]bool, error) {
	return nil, errUnsupported
}

func (*Store) NativeReasoningCurrent(context.Context, string, CursorState) (bool, error) {
	return false, errUnsupported
}
func (*Store) SaveNativeReasoning(context.Context, string, CursorState, []NativeReasoning) error {
	return errUnsupported
}
