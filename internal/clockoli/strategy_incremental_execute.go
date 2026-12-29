package clockoli

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type strategyIncrementalSummary struct {
	New, Reviewed, Reused, Deferred  int
	Cases, Packets, Calls, Published int
	Awaiting, Withheld, Invalid      int
	RepairDeferred                   int
	Resources                        resourceReconciliation
	Backlog                          strategyBacklogReport
	lifecycleScope                   string
}

type strategyCountingRunner struct {
	next  ap.StructuredRunner
	calls int
}

func (r *strategyCountingRunner) RunStructured(ctx context.Context, request ap.BatchRequest, schema []byte) (ap.StructuredResult, error) {
	r.calls++
	return r.next.RunStructured(ctx, request, schema)
}

// Candidate aliases are assigned in canonical key order. Complete siblings
// from an identical saved packet preserve that ordering even after the
// reporting catalog has changed. Publication still checks current authorization.
func strategyPacketRepairPlan(ctx context.Context, store *activitystore.Store, scope, model string, event d.Event, prior activitystore.ReconciliationCaseSnapshot, instruction string, taskIDs map[string]string) (d.Plan, error) {
	if event.Unsafe || instruction == "" || prior.InstructionDigest != instruction {
		return d.Plan{}, nil
	}
	ids, err := store.PacketRepairCandidates(ctx, scope, event.Evidence, prior.PacketContextID, model)
	if err != nil || len(ids) == 0 {
		return d.Plan{}, err
	}
	var keys []string
	mapped := map[string]bool{}
	for key, id := range taskIDs {
		if !slices.Contains(ids, id) {
			continue
		}
		if mapped[id] {
			return d.Plan{}, activitystore.ErrConflict
		}
		mapped[id] = true
		keys = append(keys, key)
	}
	if len(keys) != len(ids) {
		return d.Plan{}, activitystore.ErrConflict
	}
	slices.Sort(keys)
	return d.Plan{
		Keys: keys, Events: map[string]d.Event{"Q1": event},
		Packets: []d.Packet{{Sessions: []d.Session{{Evaluate: []d.Turn{{ID: "Q1"}}}}}},
	}, nil
}

func strategySelectionSubset(all strategyCaseSelection, chosen map[string]bool) strategyCaseSelection {
	all.Selected = chosen
	return all
}

// strategyExecuteIncremental does no inference when all native cases are
// unchanged. A validated but unpublished packet is replayed per case first;
// uncertain attempts are held back without delaying independent fresh work.
func strategyExecuteIncremental(ctx context.Context, store *activitystore.Store, scope, model, root string, runner ap.StructuredRunner, events []d.Event, records []d.Record, taskIDs map[string]string, windowStart, asOf time.Time, depth int, reviewDelay time.Duration, verify ...func() error) (strategyIncrementalSummary, error) {
	selection, err := strategySelectCases(ctx, store, scope, model, events, records, taskIDs, windowStart.UnixMilli(), asOf.UnixMilli(), int64(depth), reviewDelay.Milliseconds())
	if err != nil {
		return strategyIncrementalSummary{}, err
	}
	return strategyExecuteSelection(ctx, store, scope, model, root, runner, events, records, taskIDs, windowStart, asOf, depth, reviewDelay, selection, verify...)
}

func strategyExecuteSelection(ctx context.Context, store *activitystore.Store, scope, model, root string, runner ap.StructuredRunner, events []d.Event, records []d.Record, taskIDs map[string]string, windowStart, asOf time.Time, depth int, reviewDelay time.Duration, selection strategyCaseSelection, verify ...func() error) (strategyIncrementalSummary, error) {
	var summary strategyIncrementalSummary
	retryAsOf := asOf
	if selection.retryAsOf != 0 {
		retryAsOf = time.UnixMilli(selection.retryAsOf)
	}
	check := func() error {
		for _, f := range verify {
			if err := f(); err != nil {
				return err
			}
		}
		return nil
	}
	summary.New, summary.Reviewed, summary.Reused, summary.Deferred = selection.New, selection.Reviewed, selection.Reused, selection.Deferred
	if len(selection.Excluded) != 0 {
		if err := check(); err != nil {
			return summary, err
		}
		published, err := strategyWithdrawGeneratedTurns(ctx, store, scope, model, selection.Excluded)
		if err != nil {
			return summary, err
		}
		summary.Published += published
	}
	if len(selection.Selected) == 0 && len(selection.RetryIDs) == 0 && len(selection.Repair) == 0 {
		return summary, nil
	}
	recovered, pending := map[string]bool{}, map[string]bool{}
	owned := map[string]strategyIncrementalResult{}
	cache := map[string]strategyRecoveredPacket{}
	var repairPoints = map[int64]strategyCaseSelection{}
	for _, event := range events {
		evidence := event.Evidence
		if !selection.Repair[evidence] {
			continue
		}
		prior := selection.Prior[evidence]
		result, found, err := strategyRecoverCase(root, evidence, prior.ContextID, model, cache)
		if err != nil || !found || result.Invocation.ContextID != prior.PacketContextID || result.Owner == d.TechnicalFailure {
			summary.RepairDeferred++
			continue
		}
		selected := map[string]bool{evidence: true}
		plan, err := strategyPacketRepairPlan(ctx, store, scope, model, event, prior, selection.InstructionDigests[evidence], taskIDs)
		if err != nil && !errors.Is(err, activitystore.ErrConflict) {
			return summary, err
		}
		if len(plan.Keys) == 0 {
			repairStart, repairEnd := windowStart, asOf
			if prior.ContextID != selection.ContextIDs[evidence] {
				// The receipt predates today's catalog. Reproduce the original,
				// keyed case identity before interpreting any packet-local T alias.
				// A time record changed since that point can make this impossible.
				repairEnd = time.UnixMilli(result.StartedMS)
				repairStart = repairEnd.Add(windowStart.Sub(asOf))
				old, ok := repairPoints[result.StartedMS]
				if !ok {
					if len(repairPoints) >= 8 {
						summary.RepairDeferred++
						continue
					}
					old, err = strategySelectCases(ctx, store, scope, model, events, records, nil, repairStart.UnixMilli(), repairEnd.UnixMilli(), int64(depth), reviewDelay.Milliseconds())
					if err != nil {
						return summary, err
					}
					repairPoints[result.StartedMS] = old
				}
				if old.ContextIDs[evidence] != prior.ContextID {
					summary.RepairDeferred++
					continue
				}
			}
			plan, err = d.PrepareIncremental(events, records, selected, repairStart.UnixMilli(), repairEnd.UnixMilli(), depth)
			if err != nil {
				return summary, err
			}
			plan, err = plan.IsolateUnsafe()
			if err != nil || len(plan.Withheld) != 0 || len(plan.Packets) != 1 {
				summary.RepairDeferred++
				continue
			}
		}

		if err := check(); err != nil {
			return summary, err
		}
		repairSelection := strategySelectionSubset(selection, selected)
		repairSelection.ContextIDs = map[string]string{evidence: prior.ContextID}
		count, err := strategyPublishIncremental(ctx, store, scope, model, plan, repairSelection, taskIDs, map[string]strategyIncrementalResult{evidence: result})
		if errors.Is(err, activitystore.ErrConflict) {
			summary.RepairDeferred++
			continue
		}
		if err != nil {
			return summary, err
		}
		summary.Published += count
	}
	for evidence := range selection.Selected {
		result, found, e := strategyRecoverCase(root, evidence, selection.attemptID(evidence), model, cache)
		if !found && e == nil && selection.ReviewAttempts[evidence] != "" {
			// Upgrades may find a receipt written under the original exact identity.
			result, found, e = strategyRecoverCase(root, evidence, selection.ContextIDs[evidence], model, cache)
		}
		switch {
		case found && e == nil && result.CaseContext != selection.ContextIDs[evidence]:
			// Packet-local aliases cannot be applied to a different catalog.
			summary.Deferred++
		case found && e != nil:
			summary.Deferred++
		case found && result.Owner == d.TechnicalFailure && hasVerifiedSemanticCase(selection.Prior[evidence]):
			// The failed review is already accounted for by its saved receipt.
			summary.Deferred++
		case found:
			recovered[evidence] = true
			owned[evidence] = result
		case e != nil:
			return summary, e
		default:
			pending[evidence] = true
		}
	}
	// Only a known, receipted technical decision can be tried once more.
	// The reservation key survives context/catalog changes and process restarts
	// for the same instruction. An uncertain retry can never be resubmitted.
	for evidence, retryID := range selection.RetryIDs {
		prior := selection.Prior[evidence]
		retry, found, e := strategyRecoverCase(root, evidence, retryID, model, cache)
		switch {
		case found && e == nil && retry.CaseContext == selection.ContextIDs[evidence] && retry.Invocation.ContextID != prior.PacketContextID:
			recovered[evidence] = true
			owned[evidence] = retry
		case found || e != nil:
			summary.Deferred++
		default:
			first, known, err := strategyRecoverCase(root, evidence, prior.ContextID, model, cache)
			if err != nil || !known || first.Owner != d.TechnicalFailure ||
				first.Invocation.ContextID != prior.PacketContextID ||
				retryAsOf.Before(time.UnixMilli(first.StartedMS).Add(reviewDelay)) {
				summary.Deferred++
				continue
			}
			pending[evidence] = true
			summary.Reviewed++
		}
	}
	if len(recovered) > 0 {
		plan, e := d.PrepareIncremental(events, records, recovered, windowStart.UnixMilli(), asOf.UnixMilli(), depth, selection.ReviewAnchor)
		if e != nil {
			return summary, e
		}
		plan, e = plan.IsolateUnsafe()
		if e != nil || len(plan.Withheld) != 0 {
			return summary, errors.New("recovered semantic case changed safety state")
		}
		if e := check(); e != nil {
			return summary, e
		}
		published, e := strategyPublishIncremental(ctx, store, scope, model, plan, strategySelectionSubset(selection, recovered), taskIDs, owned)
		if e != nil {
			return summary, e
		}
		summary.Published += published
		summary.Invalid += strategyInvalidResults(owned)
	}
	if len(pending) == 0 {
		return summary, nil
	}
	plan, err := d.PrepareIncremental(events, records, pending, windowStart.UnixMilli(), asOf.UnixMilli(), depth, selection.ReviewAnchor)
	if err != nil {
		return summary, err
	}
	plan, err = plan.IsolateUnsafe()
	if err != nil {
		return summary, err
	}
	summary.Cases += len(plan.Events)
	summary.Packets += len(plan.Packets)
	summary.Awaiting += len(plan.Events)
	if len(plan.Keys) > 0 {
		summary.Awaiting = 0
	}
	summary.Withheld += len(plan.Withheld)
	if len(plan.Packets) > 0 && runner == nil {
		return summary, errors.New("semantic provider unavailable")
	}
	results := map[string]strategyIncrementalResult{}
	counted := &strategyCountingRunner{next: runner}
	progress, tracking := runner.(lifecycleProvider)
	if tracking && len(plan.Packets) > 0 {
		progress.prepare(plan.Packets)
	}
	var invocationErr error
	limited := false
	for i, packet := range plan.Packets {
		if selection.packetLimit != 0 && i >= selection.packetLimit {
			limited = true
			break
		}
		// The disk marker precedes transmission. Even if the provider call
		// fails, later packets are not automatically attempted this pass.
		if e := check(); e != nil {
			return summary, e
		}
		before := counted.calls
		fresh, e := strategyRunPacket(ctx, counted, model, root, packet, plan.Events, selection)
		summary.Calls = counted.calls
		if counted.calls > before && !errors.Is(e, ap.ErrAuthenticationRejected) {
			// Failed reviews keep the prior decision active and reset the
			// cooldown. Successful receipts can still publish after a restart.
			for _, session := range packet.Sessions {
				for _, turn := range session.Evaluate {
					evidence := plan.Events[turn.ID].Evidence
					if selection.ReviewAttempts[evidence] != "" && (e != nil || fresh[evidence].Owner == d.TechnicalFailure) {
						if err := store.RecordReconciliationReviewAttempt(ctx, scope, evidence, model, selection.Versions[evidence], selection.ReviewedMS); err != nil {
							return summary, err
						}
					}
				}
			}
		}
		if e != nil {
			invocationErr = e
			break // A provider failure does not justify another call this wake.
		}
		if tracking {
			progress.verified(fresh)
		}
		for evidence, result := range fresh {
			results[evidence] = result
		}
	}
	if invocationErr != nil || limited {
		if len(results) == 0 {
			return summary, invocationErr
		}
		pending = make(map[string]bool, len(results))
		for evidence := range results {
			pending[evidence] = true
		}
		plan, err = d.PrepareIncremental(events, records, pending, windowStart.UnixMilli(), asOf.UnixMilli(), depth, selection.ReviewAnchor)
		if err != nil {
			return summary, err
		}
		plan, err = plan.IsolateUnsafe()
		if err != nil || len(plan.Withheld) != 0 {
			return summary, errors.New("received semantic cases changed safety state")
		}
	}
	if err := check(); err != nil {
		return summary, err
	}
	published, err := strategyPublishIncremental(ctx, store, scope, model, plan, strategySelectionSubset(selection, pending), taskIDs, results)
	if err != nil {
		return summary, err
	}
	summary.Published += published
	summary.Invalid += strategyInvalidResults(results)
	return summary, invocationErr
}

func strategyInvalidResults(results map[string]strategyIncrementalResult) int {
	n := 0
	for _, result := range results {
		if result.Owner == d.TechnicalFailure {
			n++
		}
	}
	return n
}
