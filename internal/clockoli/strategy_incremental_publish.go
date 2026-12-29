package clockoli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Clockoli/cli/internal/activitystore"
	d "github.com/Clockoli/cli/internal/strategyd"
)

// strategyIncrementalResult is one validated native case and its original
// invocation. The packet may later be regrouped without losing this result.
type strategyIncrementalResult struct {
	Invocation  activitystore.AttributionInvocation
	Owner       string
	AttemptID   string
	CaseContext string
	StartedMS   int64
}

func hasVerifiedSemanticCase(prior activitystore.ReconciliationCaseSnapshot) bool {
	return !prior.Retired && (prior.State == "assigned" || prior.State == "unrelated" || prior.State == "unresolved")
}

// strategyPublishIncremental replaces individual native cases atomically. It
// keeps packet provenance in ContextID and a separate stable case dependency
// in CaseContextID. The active-engine CAS prevents counting both MVP and D.
func strategyPublishIncremental(ctx context.Context, store *activitystore.Store, scope, model string, plan d.Plan, selection strategyCaseSelection, taskIDs map[string]string, results map[string]strategyIncrementalResult) (int, error) {
	if len(plan.Events) != len(selection.Selected) {
		return 0, errors.New("incomplete incremental semantic plan")
	}
	revision, valid, err := store.TimeScopeRevision(ctx, scope)
	if err != nil || !valid {
		return 0, activitystore.ErrConflict
	}
	versions := map[string]int64{}
	for _, key := range plan.Keys {
		id := taskIDs[key]
		if id == "" {
			return 0, errors.New("missing authorized task identity")
		}
		v, found, e := store.AttributionTaskRevision(ctx, id)
		if e != nil || !found {
			return 0, activitystore.ErrConflict
		}
		versions[id] = v
	}
	owners := map[string]string{}
	calls := map[string]activitystore.AttributionInvocation{}
	used := map[string]bool{}
	for _, packet := range plan.Packets {
		for _, s := range packet.Sessions {
			for _, turn := range s.Evaluate {
				evidence := plan.Events[turn.ID].Evidence
				result, ok := results[evidence]
				if !ok || used[evidence] || owners[turn.ID] != "" || result.Owner == "" || result.Invocation.ID == "" || result.Invocation.ModelID != model || result.Invocation.PromptVersion != "session-d" {
					return 0, errors.New("invalid incremental ownership")
				}
				used[evidence] = true
				owners[turn.ID] = result.Owner
				calls[turn.ID] = result.Invocation
			}
		}
	}
	if len(used) != len(results) {
		return 0, errors.New("unselected native case result")
	}
	withheld := map[string]bool{}
	for _, q := range plan.Withheld {
		withheld[q] = true
	}
	for i := 1; i <= len(plan.Events); i++ {
		q := fmt.Sprint("Q", i)
		if withheld[q] {
			continue
		}
		if len(plan.Keys) == 0 {
			if owners[q] != "" {
				return 0, errors.New("ownership without task catalog")
			}
			continue
		}
		if owners[q] == "" {
			return 0, errors.New("missing validated semantic ownership")
		}
	}
	// Usage is immutable and idempotent. Saving it first permits recovery if a
	// later publication CAS fails after a provider response has been received.
	seenCall := map[string]bool{}
	for _, result := range results {
		if seenCall[result.Invocation.ID] {
			continue
		}
		seenCall[result.Invocation.ID] = true
		if err := store.SaveAttributionInvocation(ctx, result.Invocation); err != nil {
			return 0, err
		}
	}
	sets := make([]activitystore.ReconciliationCandidateSet, 0, len(plan.Events))
	for i := 1; i <= len(plan.Events); i++ {
		q := fmt.Sprint("Q", i)
		e := plan.Events[q]
		if !selection.Selected[e.Evidence] || selection.ContextIDs[e.Evidence] == "" || selection.InstructionDigests[e.Evidence] == "" {
			return 0, errors.New("semantic case identity changed")
		}
		ob, found, err := store.ReconciliationObservationByID(ctx, e.Evidence)
		if err != nil || !found || ob.Role != "user" || ob.TimestampMS != e.At {
			return 0, activitystore.ErrConflict
		}
		state, owner := "assigned", owners[q]
		if withheld[q] || owner == d.TechnicalFailure {
			state = d.TechnicalFailure
			if hasVerifiedSemanticCase(selection.Prior[e.Evidence]) {
				// A failed review cannot withdraw earlier valid work.
				continue
			}
		} else if len(plan.Keys) == 0 {
			state = "awaiting_task"
		} else if owner == "unrelated" || owner == "unresolved" {
			state = owner
		}
		contextID := selection.ContextIDs[e.Evidence]
		call := calls[q]
		if call.ID != "" {
			contextID = call.ContextID
		}
		setID := store.ScopedID("strategy-d-incremental-set-v1", scope, e.Evidence, contextID)
		set := activitystore.ReconciliationCandidateSet{
			ScopeID: scope, EvidenceID: e.Evidence, AlgorithmVersion: "strategy-d", ModelID: model, PromptVersion: "session-d",
			ExpectedVersion: selection.Versions[e.Evidence], CandidateSetID: setID, ContextID: contextID,
			CaseContextID: selection.ContextIDs[e.Evidence], InstructionDigest: selection.InstructionDigests[e.Evidence],
			SourceID: ob.SourceID, SourceCursor: ob.SourceCursor, ScopeRevision: revision, SemanticState: state,
			Activate: state == "assigned" || state == "unrelated",
		}
		set.ReviewDigest, set.ReviewedMS = selection.ReviewDigests[e.Evidence], selection.ReviewedMS
		if withheld[q] {
			set.LocalDisposition = "validation_v2"
		}
		if set.Activate {
			if active, found, e := store.ReadReconciliationActiveEngine(ctx, scope, e.Evidence); e != nil {
				return 0, e
			} else if found {
				set.ActiveFromAlgorithm, set.ActiveFromModel, set.ActiveFromPrompt = active.Algorithm, active.Model, active.Prompt
			}
		}
		if state == "assigned" || state == "unrelated" || state == "unresolved" {
			chosen := strings.Split(owner, "+")
			for j, key := range plan.Keys {
				task := taskIDs[key]
				decision := activitystore.ReconciliationDecision{
					ID: store.ScopedID("strategy-d-incremental-decision-v1", setID, task), EvidenceID: e.Evidence,
					ContextID: contextID, TaskID: task, CandidateID: store.ScopedID("strategy-d-incremental-choice-v1", e.Evidence, task),
					CandidateSetID: setID, ModelID: model, PromptVersion: "session-d", AlgorithmVersion: "strategy-d",
					TaskRevision: versions[task], ScopeID: scope, ScopeRevision: revision,
					SourceID: ob.SourceID, SourceCursor: ob.SourceCursor, Category: "semantic", Outcome: "abstained",
					SemanticState: state, InvocationID: call.ID,
				}
				if slices.Contains(chosen, fmt.Sprint("T", j+1)) {
					decision.Outcome = "linked"
					decision.Links = []string{task}
				}
				set.Decisions = append(set.Decisions, decision)
			}
		}
		sets = append(sets, set)
	}
	if len(sets) == 0 {
		return 0, nil
	}
	published, err := store.PublishReconciliationCandidateSetsPreservingManual(ctx, sets)
	if err != nil {
		return 0, err
	}
	return published, nil
}

// Supersede only a previously published generated IDE prompt. An empty
// unrelated envelope withdraws its automatic links through ordinary Git
// reconciliation, while the local disposition records why it is excluded.
func strategyWithdrawGeneratedTurns(ctx context.Context, store *activitystore.Store, scope, model string, excluded map[string]d.Event) (int, error) {
	revision, valid, err := store.TimeScopeRevision(ctx, scope)
	if err != nil || !valid {
		return 0, activitystore.ErrConflict
	}
	sets := make([]activitystore.ReconciliationCandidateSet, 0, len(excluded))
	for evidence, event := range excluded {
		protected, err := store.ReconciliationManualProtected(ctx, scope, evidence)
		if err != nil {
			return 0, err
		}
		if protected {
			continue
		}
		ob, found, err := store.ReconciliationObservationByID(ctx, evidence)
		if err != nil || !found || ob.Role != "user" || ob.TimestampMS != event.At {
			return 0, activitystore.ErrConflict
		}
		active, found, err := store.ReadReconciliationActiveEngine(ctx, scope, evidence)
		if err != nil || !found {
			return 0, activitystore.ErrConflict
		}
		set := activitystore.ReconciliationCandidateSet{
			ScopeID: scope, EvidenceID: evidence, AlgorithmVersion: "strategy-d", ModelID: model, PromptVersion: "session-d",
			SourceID: ob.SourceID, SourceCursor: ob.SourceCursor, ScopeRevision: revision, SemanticState: "unrelated",
			LocalDisposition: "excluded_ide", Activate: true,
			ActiveFromAlgorithm: active.Algorithm, ActiveFromModel: active.Model, ActiveFromPrompt: active.Prompt,
		}
		set.ExpectedVersion, err = store.ReconciliationCandidateSetVersion(ctx, set)
		if err != nil {
			return 0, err
		}
		set.ContextID = store.ScopedID("strategy-d-excluded-ide-v1", scope, evidence, model)
		set.CaseContextID = set.ContextID
		set.CandidateSetID = store.ScopedID("strategy-d-incremental-set-v1", scope, evidence, set.ContextID)
		sets = append(sets, set)
	}
	if len(sets) == 0 {
		return 0, nil
	}
	return store.PublishReconciliationCandidateSetsPreservingManual(ctx, sets)
}
