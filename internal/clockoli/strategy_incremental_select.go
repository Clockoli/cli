package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/Clockoli/cli/internal/activitystore"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type strategyCaseSelection struct {
	Selected                        map[string]bool
	ContextIDs                      map[string]string
	InstructionDigests              map[string]string
	Versions                        map[string]int64
	Prior                           map[string]activitystore.ReconciliationCaseSnapshot
	RetryIDs                        map[string]string
	Repair                          map[string]bool
	New, Reviewed, Deferred, Reused int
}

func (s strategyCaseSelection) attemptID(evidence string) string {
	if retry := s.RetryIDs[evidence]; retry != "" {
		return retry
	}
	return s.ContextIDs[evidence]
}

// strategySelectCases is independent of packet Q/S numbering. The local
// digest covers the current native instruction, preceding native user turns,
// and the authorized catalog known at this processing point. Resource changes
// and later messages cannot alter an existing case identity.
func strategySelectCases(ctx context.Context, store *activitystore.Store, scope, model string, events []d.Event, records []d.Record, windowStart, asOf, depth, reviewDelayMS int64) (strategyCaseSelection, error) {
	var out strategyCaseSelection
	if windowStart >= asOf || depth < 0 || depth > 1000 || reviewDelayMS < 0 {
		return out, errors.New("invalid incremental selection")
	}
	catalogID, err := strategyCatalogIdentity(store, records, windowStart, asOf)
	if err != nil {
		return out, err
	}
	events = append([]d.Event(nil), events...)
	sort.SliceStable(events, func(i, j int) bool {
		a, b := events[i], events[j]
		if a.At != b.At {
			return a.At < b.At
		}
		if a.Agent != b.Agent {
			return a.Agent < b.Agent
		}
		if a.Root != b.Root {
			return a.Root < b.Root
		}
		if a.Ordinal != b.Ordinal {
			return a.Ordinal < b.Ordinal
		}
		return a.Evidence < b.Evidence
	})
	out.Selected = map[string]bool{}
	out.ContextIDs = map[string]string{}
	out.InstructionDigests = map[string]string{}
	out.Versions = map[string]int64{}
	out.Prior = map[string]activitystore.ReconciliationCaseSnapshot{}
	out.RetryIDs = map[string]string{}
	out.Repair = map[string]bool{}
	type session struct{ agent, root string }
	history := map[session][]d.Event{}
	seen := map[string]bool{}
	for _, e := range events {
		if e.At >= asOf {
			continue
		}
		if e.Evidence == "" || e.Root == "" || seen[e.Evidence] {
			return out, errors.New("duplicate native instruction")
		}
		seen[e.Evidence] = true
		k := session{e.Agent, e.Root}
		instructionID := store.ScopedID("strategy-d-instruction-v1", e.Text)
		parts := []string{scope, e.Evidence, instructionID, catalogID, model, "session-d"}
		parts = append(parts, e.Titles...)
		for _, prior := range history[k] {
			parts = append(parts, prior.Evidence, fmt.Sprint(prior.At), prior.Text)
		}
		contextID := store.ScopedID("strategy-d-case-v1", parts...)
		out.ContextIDs[e.Evidence] = contextID
		out.InstructionDigests[e.Evidence] = instructionID
		if depth > 0 {
			history[k] = append(history[k], e)
			if int64(len(history[k])) > depth {
				history[k] = history[k][len(history[k])-int(depth):]
			}
		}
		prior, found, err := store.ReadReconciliationCaseSnapshot(ctx, scope, e.Evidence, "strategy-d", model, "session-d")
		if err != nil {
			return out, err
		}
		if found {
			out.Versions[e.Evidence] = prior.Version
			out.Prior[e.Evidence] = prior
		}
		if e.At < windowStart {
			continue // Preceding native turns contribute context, not new work.
		}
		manual, err := store.ReconciliationManualProtected(ctx, scope, e.Evidence)
		if err != nil {
			return out, err
		}
		if manual {
			continue // Keep native context, but never classify a manually protected case.
		}
		switch {
		case !found || prior.Retired:
			out.Selected[e.Evidence] = true
			out.New++
		case prior.InstructionDigest != "" && prior.InstructionDigest != instructionID:
			out.Selected[e.Evidence] = true
			out.Reviewed++
		case prior.MissingDecisions && hasVerifiedSemanticCase(prior):
			// A publication envelope can outlive decision rows on old
			// ledgers. Restore it from its exact receipt, never pay for a
			// new classification merely to repair the resource ledger.
			out.Repair[e.Evidence] = true
		case prior.State == d.TechnicalFailure:
			// A receipt, rather than elapsed time alone, is needed to retry.
			out.RetryIDs[e.Evidence] = store.ScopedID("strategy-d-technical-retry-v1", scope, model, e.Evidence, instructionID)
		case prior.ContextID == contextID:
			out.Reused++
		case asOf-e.At >= reviewDelayMS:
			out.Selected[e.Evidence] = true
			out.Reviewed++
		default:
			out.Deferred++
		}
	}
	return out, nil
}

func strategyCatalogIdentity(store *activitystore.Store, records []d.Record, windowStart, asOf int64) (string, error) {
	point, err := d.PrepareChronological(nil, records, windowStart, asOf, asOf)
	if err != nil {
		return "", err
	}
	available := map[string]bool{}
	for _, key := range point.Keys {
		available[key] = true
	}
	var catalogParts []string
	for _, r := range records {
		if r.Known > asOf || r.Start >= asOf || r.End <= windowStart || !available[r.Key] {
			continue
		}
		end := fmt.Sprint(r.End)
		if r.Open {
			end = "open"
		}
		encoded, _ := json.Marshal([]string{r.Key, r.Title, r.Description, fmt.Sprint(r.Start), end})
		catalogParts = append(catalogParts, string(encoded))
	}
	sort.Strings(catalogParts)
	return store.ScopedID("strategy-d-catalog-v1", catalogParts...), nil
}
