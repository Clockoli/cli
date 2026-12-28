package activitystore

import "github.com/Clockoli/cli/internal/agentrecord"

// PublicationWork is the unaggregated counterpart to the work report. Its
// handles are private to the ledger; the publisher rekeys them for storage.
type PublicationWork struct {
	Requests          map[string]*PublicationRequest
	RetainedReasoning []NativeReasoning
	Measurements      map[[2]string]*PublicationMeasurement
	Unrelated         map[string]bool
	Rejected          map[string][]string
	Assigned          map[string][]string
	Sessions          map[string]string
	Excluded          int
	DeferredResources int
	Exclusions        map[string]int
	RequestsSeen      int
	SessionsSeen      int
	DecisionRows      int
	LinksSeen         int
	Total             NativeWork
	Tasks             map[string]*NativeWork
}
type PublicationRequest struct {
	Agent, PrimaryModel string
	Reasoning           *NativeReasoning
	ParentUsagePending  bool
	Observed            int64
	Tasks               map[string]bool
}
type PublicationMeasurement struct {
	Kind, Basis, Model string
	Reasoning          *agentrecord.ReasoningConfig
	SessionGroup       string
	At                 int64
	Duration           *int64
	// The existing accountor defines these as uncached input, cached reads,
	// cache writes, output, included reasoning, and verified native total.
	Counters        [6]*int64
	Requests, Tasks map[string]bool
}

type NativeReasoning struct {
	Kind, Identity, Model, Session string
	At                             int64
	Config                         agentrecord.ReasoningConfig
}
