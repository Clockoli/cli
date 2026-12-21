package clockoli

import (
	"context"
	"errors"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type strategyIncrementalSummary struct {
	New, Reviewed, Reused, Deferred  int
	Cases, Packets, Calls, Published int
	Awaiting, Withheld               int
}

type strategyCountingRunner struct {
	next  ap.StructuredRunner
	calls int
}

func (r *strategyCountingRunner) RunStructured(ctx context.Context, request ap.BatchRequest, schema []byte) (ap.StructuredResult, error) {
	r.calls++
	return r.next.RunStructured(ctx, request, schema)
}

func strategySelectionSubset(all strategyCaseSelection, chosen map[string]bool) strategyCaseSelection {
	all.Selected = chosen
	return all
}

// strategyExecuteIncremental does no inference when all native cases are
// unchanged. A validated but unpublished packet is replayed per case first;
// uncertain attempts are held back without delaying independent fresh work.
func strategyExecuteIncremental(ctx context.Context, store *activitystore.Store, scope, model, root string, runner ap.StructuredRunner, events []d.Event, records []d.Record, taskIDs map[string]string, windowStart, asOf time.Time, depth int, reviewDelay time.Duration, verify ...func() error) (strategyIncrementalSummary, error) {
	var summary strategyIncrementalSummary
	check := func() error {
		for _, f := range verify {
			if err := f(); err != nil {
				return err
			}
		}
		return nil
	}
	selection, err := strategySelectCases(ctx, store, scope, model, events, records, windowStart.UnixMilli(), asOf.UnixMilli(), int64(depth), reviewDelay.Milliseconds())
	if err != nil {
		return summary, err
	}
	summary.New, summary.Reviewed, summary.Reused, summary.Deferred = selection.New, selection.Reviewed, selection.Reused, selection.Deferred
	if len(selection.Selected) == 0 {
		return summary, nil
	}
	recovered, pending := map[string]bool{}, map[string]bool{}
	owned := map[string]strategyIncrementalResult{}
	for evidence := range selection.Selected {
		result, found, e := strategyRecoverCase(root, evidence, selection.ContextIDs[evidence], model)
		switch {
		case found && e != nil:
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
	if len(recovered) > 0 {
		plan, e := d.PrepareIncremental(events, records, recovered, windowStart.UnixMilli(), asOf.UnixMilli(), depth)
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
	}
	if len(pending) == 0 {
		return summary, nil
	}
	plan, err := d.PrepareIncremental(events, records, pending, windowStart.UnixMilli(), asOf.UnixMilli(), depth)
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
	for _, packet := range plan.Packets {
		// The disk marker precedes transmission. Even if the provider call
		// fails, later packets are not automatically attempted this pass.
		if e := check(); e != nil {
			return summary, e
		}
		fresh, e := strategyRunPacket(ctx, counted, model, root, packet, plan.Events, selection)
		summary.Calls = counted.calls
		if e != nil {
			return summary, e
		}
		for evidence, result := range fresh {
			results[evidence] = result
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
	return summary, nil
}
