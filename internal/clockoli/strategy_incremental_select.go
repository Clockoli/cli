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
	Excluded                        map[string]d.Event
	ReviewDigests                   map[string]string
	ReviewedMS                      int64
	ReviewAnchor                    map[string]d.Event
	ContextIDs                      map[string]string
	InstructionDigests              map[string]string
	Versions                        map[string]int64
	Prior                           map[string]activitystore.ReconciliationCaseSnapshot
	RetryIDs                        map[string]string
	ReviewAttempts                  map[string]string
	Repair                          map[string]bool
	New, Reviewed, Deferred, Reused int
	packetLimit                     int
	retryAsOf                       int64
}

type strategySelectionOptions struct {
	observations     map[string]bool
	now              int64
	preserveAssigned bool
}

func (s strategyCaseSelection) attemptID(evidence string) string {
	if retry := s.RetryIDs[evidence]; retry != "" {
		return retry
	}
	if review := s.ReviewAttempts[evidence]; review != "" {
		return review
	}
	return s.ContextIDs[evidence]
}

// strategySelectCases is independent of packet Q/S numbering. The local
// digest covers the current native instruction, preceding native user turns,
// and the authorized catalog known at this processing point. Resource changes
// and later messages cannot alter an existing case identity.
func strategySelectCases(ctx context.Context, store *activitystore.Store, scope, model string, events []d.Event, records []d.Record, taskIDs map[string]string, windowStart, asOf, depth, reviewDelayMS int64, options ...strategySelectionOptions) (strategyCaseSelection, error) {
	var out strategyCaseSelection
	if windowStart >= asOf || depth < 0 || depth > 1000 || reviewDelayMS < 0 {
		return out, errors.New("invalid incremental selection")
	}
	catalogID, activeKeys, err := strategyCatalogIdentity(store, records, windowStart, asOf)
	if err != nil {
		return out, err
	}
	activeTasks := map[string]bool{}
	for key := range activeKeys {
		if id := taskIDs[key]; id != "" {
			activeTasks[id] = true
		}
	}
	phrases := strategyReviewPhrases(records, taskIDs, activeKeys, asOf)
	taskDescriptions := map[string][]string{}
	for _, r := range records {
		if r.Known <= asOf && r.Start < asOf && r.End > windowStart && activeKeys[r.Key] {
			task := taskIDs[r.Key]
			if task != "" {
				description, _ := json.Marshal([]string{task, r.Title, r.Description})
				taskDescriptions[task] = append(taskDescriptions[task], string(description))
			}
		}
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
	out.Excluded = map[string]d.Event{}
	out.ReviewDigests = map[string]string{}
	out.ReviewAnchor = map[string]d.Event{}
	out.ContextIDs = map[string]string{}
	out.InstructionDigests = map[string]string{}
	out.Versions = map[string]int64{}
	out.Prior = map[string]activitystore.ReconciliationCaseSnapshot{}
	out.RetryIDs = map[string]string{}
	out.ReviewAttempts = map[string]string{}
	out.Repair = map[string]bool{}
	var policy strategySelectionOptions
	if len(options) != 0 {
		policy = options[0]
	}
	reviewAt := asOf
	if policy.now != 0 {
		reviewAt = policy.now
		out.retryAsOf = reviewAt
	}
	out.ReviewedMS = reviewAt
	type session struct{ agent, root string }
	history := map[session][]d.Event{}
	reviewHistory := map[session]strategyReviewAnchor{}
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
		if e.Excluded {
			if e.ContextOnly || (policy.observations != nil && !policy.observations[e.Evidence]) {
				continue
			}
			active, hasActive, err := store.ReadReconciliationActiveEngine(ctx, scope, e.Evidence)
			if err != nil {
				return out, err
			}
			if !hasActive {
				continue
			}
			current, found, err := store.ReadReconciliationCaseSnapshot(ctx, scope, e.Evidence, active.Algorithm, active.Model, active.Prompt)
			if err != nil {
				return out, err
			}
			if found && !current.Retired && (current.State == "assigned" || current.State == "legacy_unknown") {
				out.Excluded[e.Evidence] = e
			}
			continue
		}
		anchor := reviewHistory[k]
		relevant := anchor.observe(e, phrases, depth)
		reviewHistory[k] = anchor
		instructionID := store.ScopedID("strategy-d-instruction-v1", e.Text)
		parts := []string{scope, e.Evidence, instructionID, model, "session-d"}
		parts = append(parts, e.Titles...)
		for _, prior := range history[k] {
			parts = append(parts, prior.Evidence, fmt.Sprint(prior.At), prior.Text)
		}
		// Keep the exact receipt identity compatible with existing packets.
		receiptParts := append([]string{scope, e.Evidence, instructionID, catalogID, model, "session-d"}, parts[5:]...)
		contextID := store.ScopedID("strategy-d-case-v1", receiptParts...)
		// Review identity covers actual prior turns and relevant task content.
		// Timer movement and duplicate intervals cannot change it.
		var descriptions []string
		for task := range relevant {
			descriptions = append(descriptions, taskDescriptions[task]...)
		}
		sort.Strings(descriptions)
		parts = append(parts, "--relevant-tasks--")
		for i, description := range descriptions {
			if i == 0 || description != descriptions[i-1] {
				parts = append(parts, description)
			}
		}
		reviewDigest := store.ScopedID("strategy-d-review-v1", parts...)
		out.ReviewDigests[e.Evidence] = reviewDigest
		out.ContextIDs[e.Evidence] = contextID
		out.InstructionDigests[e.Evidence] = instructionID
		if depth > 0 {
			history[k] = append(history[k], e)
			if int64(len(history[k])) > depth {
				history[k] = history[k][len(history[k])-int(depth):]
			}
		}
		if e.ContextOnly || policy.observations != nil && !policy.observations[e.Evidence] {
			continue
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
		case policy.preserveAssigned && prior.State == "assigned" && prior.InstructionDigest == instructionID:
			// Keep established ownership through rolling candidate windows.
			// Evidence revisions and missing decision rows are handled above.
			out.Reused++
		case prior.State == d.TechnicalFailure:
			if prior.ContextID == prior.PacketContextID {
				// A locally withheld case has no provider receipt. Revalidate old
				// cases once when the local validation policy has changed.
				if prior.LocalDisposition == "" && !e.Unsafe {
					out.Selected[e.Evidence] = true
					out.Reviewed++
				} else {
					out.Reused++
				}
				continue
			}
			out.RetryIDs[e.Evidence] = store.ScopedID("strategy-d-technical-retry-v1", scope, model, e.Evidence, instructionID)
		case prior.ContextID == contextID:
			out.Reused++
		default:
			equivalent := prior.ReviewDigest == "" || prior.ReviewDigest == reviewDigest
			lastReview := prior.ReviewedMS
			switch prior.State {
			case "awaiting_task":
				// No classification was attempted with the empty catalog.
				if len(activeKeys) == 0 {
					out.Reused++
					continue
				}
				equivalent = false
				if lastReview == 0 {
					lastReview = e.At
				}
			case "assigned":
				// The explicit import/match path retains its existing review
				// behavior. Background matching preserves assigned cases above.
				equivalent = false
				if lastReview == 0 {
					lastReview = e.At
				}
			}
			due := !equivalent && lastReview > 0 && reviewAt-lastReview >= reviewDelayMS
			if (prior.State == "unrelated" || prior.State == "unresolved") && len(relevant) > 0 && len(activeTasks) > 0 {
				previous, err := store.ReconciliationCaseCandidates(ctx, scope, e.Evidence, "strategy-d", model, "session-d", prior.Version)
				if err != nil {
					return out, err
				}
				plausible := false
				for task := range activeTasks {
					if !previous[task] {
						plausible = plausible || relevant[task]
					}
				}
				if plausible && anchor.event.Evidence != e.Evidence && anchor.event.Evidence != "" {
					out.ReviewAnchor[e.Evidence] = anchor.event
				}
				due = due || plausible
			}
			if due {
				if prior.State == "unrelated" || prior.State == "unresolved" {
					out.ReviewAttempts[e.Evidence] = store.ScopedID("strategy-d-review-attempt-v1", scope, model, e.Evidence, reviewDigest, fmt.Sprint(prior.Version))
				}
				out.Selected[e.Evidence] = true
				out.Reviewed++
			} else if !equivalent {
				out.Deferred++
			} else {
				out.Reused++
			}
		}
	}
	return out, nil
}

func strategyCatalogIdentity(store *activitystore.Store, records []d.Record, windowStart, asOf int64) (string, map[string]bool, error) {
	point, err := d.PrepareChronological(nil, records, windowStart, asOf, asOf)
	if err != nil {
		return "", nil, err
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
	return store.ScopedID("strategy-d-catalog-v1", catalogParts...), available, nil
}
