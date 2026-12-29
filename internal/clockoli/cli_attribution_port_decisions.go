package clockoli

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
)

// PortTaskEvidence is supplied from the validated complete time snapshot and
// the store's current task revision, not reconstructed from provider text.
type PortTaskEvidence struct {
	URL, TaskID string
	Revision    int64
}

// PortActivityEvidence must identify an exact collected observation and its
// complete source cursor. The caller must establish native provenance; a nearby
// timestamp or a matching excerpt does not establish this mapping.
type PortActivityEvidence struct {
	ID, SourceID string
	Cursor       activitystore.CursorState
}

// PortDecisionTranslation accepts the frozen preflight draft/trace, an already
// validated batch response, and caller-supplied alias mappings. Overrides are
// per activity alias and task alias: presence with true confirms, false rejects.
// The caller must obtain those from durable candidate-scoped manual decisions.
// This pure translator does not write, look up overrides, or invoke a provider.
type PortDecisionTranslation struct {
	// Offline collection has no provider response. Leave semantic cases pending.
	deterministicOnly                                        bool
	retained                                                 map[string]activitystore.ReconciliationCandidateSet
	Draft, Trace                                             []byte
	Results                                                  []attributionprovider.BatchDecision
	Tasks                                                    map[string]PortTaskEvidence
	Evidence                                                 map[string]PortActivityEvidence
	Overrides                                                map[string]map[string]bool
	ScopeID                                                  string
	ScopeRevision                                            int64
	ModelID, PromptVersion, AlgorithmVersion, BatchContextID string
	// Set only after persisting the exact batch outbox. Publication must bind
	// this ID to the matching ReconciliationInvocationContext for every row.
	InvocationID string
}

func portTranslationError() error {
	return errors.New("port decisions: invalid or incomplete alias mapping")
}

func portDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32 && hex.EncodeToString(decoded) == value
}

// TranslatePortDecisions yields one row per eligible task/observation pair,
// including unselected offers and deterministic pairs. Each linked row stores
// its own task edge once; the batch invocation remains shared across rows.
// The caller publishes each evidence's complete set atomically after checking
// the current scope/task/source revisions. Translation itself does not publish.
func TranslatePortDecisions(s *activitystore.Store, in PortDecisionTranslation) ([]activitystore.ReconciliationDecision, error) {
	if s == nil || !portDigest(in.ScopeID) || in.ScopeRevision < 0 || in.ModelID == "" || in.PromptVersion == "" || in.AlgorithmVersion == "" || !portDigest(in.BatchContextID) || in.InvocationID != "" && !portDigest(in.InvocationID) {
		return nil, portTranslationError()
	}
	var draft struct {
		Version     int `json:"version"`
		TaskCatalog []struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"task_catalog"`
		Cases []struct {
			ID      string   `json:"case_id"`
			Options []string `json:"task_options"`
		} `json:"cases"`
	}
	var trace struct {
		Version int `json:"version"`
		Offers  map[string]map[string]struct {
			Status string `json:"status"`
		} `json:"offers"`
		Deterministic []struct {
			Activity string `json:"activity_alias"`
			Task     string `json:"task_id"`
			Kind     string `json:"kind"`
		} `json:"deterministic"`
	}
	if json.Unmarshal(in.Draft, &draft) != nil || json.Unmarshal(in.Trace, &trace) != nil || draft.Version != 4 || trace.Version != 4 || len(draft.TaskCatalog) == 0 && (len(draft.Cases) != 0 || len(trace.Offers) != 0) || trace.Offers == nil || len(trace.Offers) > 8192 {
		return nil, portTranslationError()
	}
	catalog := map[string]bool{}
	keyedTasks := map[string]bool{}
	for alias, mapped := range in.Tasks {
		if !clockolitime.ValidTaskIdentity(mapped.URL) || alias != runPreparationTaskAlias(mapped.URL) || !portDigest(mapped.TaskID) || mapped.Revision < 1 || keyedTasks[mapped.TaskID] {
			return nil, portTranslationError()
		}
		keyedTasks[mapped.TaskID] = true
	}
	for _, t := range draft.TaskCatalog {
		mapped, ok := in.Tasks[t.ID]
		if !ok || !clockolitime.ValidTaskIdentity(t.URL) || t.ID != runPreparationTaskAlias(t.URL) || mapped.URL != t.URL || catalog[t.ID] {
			return nil, portTranslationError()
		}
		catalog[t.ID] = true
	}
	cases := make([]attributionprovider.BatchCase, 0, len(draft.Cases))
	caseOptions := map[string]map[string]bool{}
	for _, c := range draft.Cases {
		if c.ID == "" || caseOptions[c.ID] != nil || len(c.Options) == 0 || trace.Offers[c.ID] == nil {
			return nil, portTranslationError()
		}
		offered := map[string]bool{}
		for _, id := range c.Options {
			if !catalog[id] || offered[id] || trace.Offers[c.ID][id].Status != "model_candidate" {
				return nil, portTranslationError()
			}
			offered[id] = true
		}
		caseOptions[c.ID] = offered
		if _, retain := in.retained[c.ID]; !retain && !in.deterministicOnly {
			cases = append(cases, attributionprovider.BatchCase{ID: c.ID, TaskOptions: c.Options})
		}
	}
	if len(cases) != len(in.Results) {
		return nil, portTranslationError()
	}
	// Re-run the public response validator; typed values alone do not prove
	// option membership, confidence, uniqueness or abstention consistency.
	encoded, _ := json.Marshal(struct {
		Results []attributionprovider.BatchDecision `json:"results"`
	}{in.Results})
	var decisions []attributionprovider.BatchDecision
	if len(cases) > 0 {
		var err error
		decisions, err = attributionprovider.DecodeBatchResponse(encoded, cases)
		if err != nil {
			return nil, portTranslationError()
		}
	}
	chosen := map[string]map[string]bool{}
	for _, d := range decisions {
		chosen[d.ID] = map[string]bool{}
		for _, id := range d.SelectedTaskIDs {
			chosen[d.ID][id] = true
		}
	}
	deterministic := map[string]map[string]bool{}
	for _, d := range trace.Deterministic {
		if d.Kind != "direct_implementation" && d.Kind != "direct_review_or_investigation" && d.Kind != "verified_actions_run" {
			return nil, portTranslationError()
		}
		if trace.Offers[d.Activity][d.Task].Status != "deterministic" || !catalog[d.Task] {
			return nil, portTranslationError()
		}
		if deterministic[d.Activity] == nil {
			deterministic[d.Activity] = map[string]bool{}
		}
		if deterministic[d.Activity][d.Task] {
			return nil, portTranslationError()
		}
		deterministic[d.Activity][d.Task] = true
	}
	aliases := make([]string, 0, len(trace.Offers))
	for alias := range trace.Offers {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	rows := []activitystore.ReconciliationDecision{}
	seenEvidence := map[string]bool{}
	for _, alias := range aliases {
		offers := trace.Offers[alias]
		evidence, ok := in.Evidence[alias]
		if !ok || !portDigest(evidence.ID) || seenEvidence[evidence.ID] || !portDigest(evidence.SourceID) || evidence.Cursor.Generation < 1 || evidence.Cursor.Status != "complete" || !portDigest(evidence.Cursor.Fingerprint) || len(offers) == 0 {
			return nil, portTranslationError()
		}
		seenEvidence[evidence.ID] = true
		if overrides := in.Overrides[alias]; len(overrides) > 0 {
			for id := range overrides {
				if _, ok := offers[id]; !ok {
					return nil, portTranslationError()
				}
			}
		}
		ids := make([]string, 0, len(offers))
		for id, offer := range offers {
			if !catalog[id] || offer.Status != "deterministic" && offer.Status != "model_candidate" || (offer.Status == "deterministic") != deterministic[alias][id] || (offer.Status == "model_candidate") != caseOptions[alias][id] {
				return nil, portTranslationError()
			}
			ids = append(ids, id)
		}
		if caseOptions[alias] != nil && len(caseOptions[alias])+len(deterministic[alias]) != len(ids) || caseOptions[alias] == nil && len(deterministic[alias]) != len(ids) {
			return nil, portTranslationError()
		}
		if key, ok := in.retained[alias]; ok {
			if key.EvidenceID != evidence.ID || len(in.Overrides[alias]) != 0 || len(deterministic[alias]) != 0 {
				return nil, portTranslationError()
			}
			continue
		}
		if in.deterministicOnly && caseOptions[alias] != nil {
			continue
		}
		sort.Strings(ids)
		if in.deterministicOnly {
			in.BatchContextID = s.ScopedID("offline-explicit-v1", in.ScopeID, evidence.ID, evidence.Cursor.Fingerprint, strings.Join(ids, "\x00"))
		}
		for _, id := range ids {
			task := in.Tasks[id]
			selected := chosen[alias][id] || deterministic[alias][id]
			_, manual := in.Overrides[alias][id]
			if manual {
				selected = in.Overrides[alias][id]
			}
			category, outcome := "semantic", "abstained"
			if deterministic[alias][id] {
				category = "explicit"
			}
			if manual {
				category = "unknown"
			}
			if selected {
				outcome = "linked"
			}
			row := activitystore.ReconciliationDecision{EvidenceID: evidence.ID, ContextID: in.BatchContextID, TaskID: task.TaskID, CandidateID: s.ScopedID("port-candidate-v4", evidence.ID, task.TaskID), CandidateSetID: s.ScopedID("port-set-v4", in.BatchContextID, alias, strings.Join(ids, "\x00")), ModelID: in.ModelID, PromptVersion: in.PromptVersion, AlgorithmVersion: in.AlgorithmVersion, TaskRevision: task.Revision, ScopeID: in.ScopeID, ScopeRevision: in.ScopeRevision, SourceID: evidence.SourceID, SourceCursor: evidence.Cursor, Category: category, Outcome: outcome}
			row.OverrideContextID = s.ScopedID("port-override-v4", in.ScopeID, evidence.ID)
			if manual {
				row.OverrideChoiceID = s.ScopedID("port-override-abstain-v4", row.OverrideContextID, row.CandidateID)
				if selected {
					row.OverrideChoiceID = task.TaskID
				}
			}
			if selected {
				row.Links = []string{task.TaskID}
			}
			if caseOptions[alias][id] && !manual {
				row.InvocationID = in.InvocationID
			}
			row.ID = s.ScopedID("port-decision-v4", row.ContextID, row.TaskID, row.CandidateSetID, strconv.FormatInt(row.TaskRevision, 10), strconv.FormatInt(row.ScopeRevision, 10), evidence.Cursor.Fingerprint, row.Outcome, strings.Join(row.Links, "\x00"), row.InvocationID)
			rows = append(rows, row)
		}
	}
	if len(rows) > 8192 || len(rows) == 0 && len(trace.Offers) != 0 && len(in.retained) == 0 && !in.deterministicOnly {
		return nil, portTranslationError()
	}
	return rows, nil
}
