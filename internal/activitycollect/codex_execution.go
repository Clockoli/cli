//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strconv"

	"github.com/Clockoli/cli/internal/activitysegment"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// A completed run can span many collection batches. Rebuild source-order
// boundaries only for a matched file, against its committed prefix checksum.
// Do not modify historical observations or trigger decision invalidation.
func CollectLinkedCodex(ctx context.Context, store *activitystore.Store, path string) error {
	id, e := store.SourceID("codex", "jsonl", path)
	if e != nil {
		return e
	}
	cursor, ok, e := store.Cursor(ctx, id)
	if e != nil || !ok {
		return e
	}
	if cursor.Status != "complete" {
		return activitystore.ErrConflict
	}
	linked, e := store.LinkedRequests(ctx, id, cursor.Generation, 0, math.MaxInt64)
	if e != nil || len(linked) == 0 {
		return e
	}
	return CollectCommittedCodex(ctx, store, path, id, cursor, linked, ai.NewCommittedJSONL(path, jsonlCursor(cursor)))
}

// CollectCommittedCodex uses the same authenticated boundary as matching.
func CollectCommittedCodex(ctx context.Context, store *activitystore.Store, path, id string, cursor activitystore.CursorState, linked map[string]string, prefix *ai.CommittedJSONL) error {
	return collectCommittedCodex(ctx, store, path, id, cursor, linked, prefix, false)
}

// CollectCodexReasoning enriches existing published work without rewriting
// span or counter rows. The ordinary changed-source pass saves both together.
func CollectCodexReasoning(ctx context.Context, store *activitystore.Store, path, id string, cursor activitystore.CursorState, linked map[string]string, prefix *ai.CommittedJSONL) error {
	if current, err := store.NativeReasoningCurrent(ctx, id, cursor); current || err != nil {
		return err
	}
	return collectCommittedCodex(ctx, store, path, id, cursor, linked, prefix, true)
}

// RecoverRetainedCodexReasoning accepts a copy only when it contains the
// exact complete prefix already authenticated by the original ledger. It
// changes configuration evidence only and leaves physical source identity,
// observations, assignments and resource rows untouched.
func RecoverRetainedCodexReasoning(ctx context.Context, store *activitystore.Store, archive, id string) error {
	committed, ok, err := store.Cursor(ctx, id)
	if err != nil {
		return err
	}
	if !ok || committed.Status != "missing" || committed.Offset <= 0 || committed.Offset != committed.SourceSize {
		return activitystore.ErrConflict
	}
	linked, err := store.RetainedCodexReasoningRequests(ctx, id)
	if err != nil {
		return err
	}
	if len(linked) == 0 {
		return activitystore.ErrConflict
	}
	source := ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: archive}
	page, err := ai.ReadLocalCodexSource(ctx, source, ai.ClockoliJSONLCursor{})
	if err != nil && !errors.Is(err, ai.ErrClockoliJSONLBudget) {
		return err
	}
	prefix := ai.NewCommittedJSONL(archive, ai.ClockoliJSONLCursor{
		Offset: committed.Offset, SourceSize: committed.SourceSize, PrefixSHA256: committed.Fingerprint, SourceID: page.Cursor.SourceID,
	})
	return collectCommittedCodex(ctx, store, archive, id, committed, linked, prefix, true)
}

func collectCommittedCodex(ctx context.Context, store *activitystore.Store, path, id string, cursor activitystore.CursorState, linked map[string]string, prefix *ai.CommittedJSONL, configOnly bool) error {

	source := ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}
	if prefix == nil || cursor.Offset != cursor.SourceSize || prefix.Offset() != cursor.Offset || prefix.Digest() != cursor.Fingerprint {
		return activitystore.ErrConflict
	}
	read, err := ai.ReadCodexCommittedPrefix(ctx, source, prefix)
	if err != nil {
		return err
	}
	var records, responses, updates []ai.LocalActivityRecord
	for _, r := range read.Records {
		if r.Kind == "token_usage_record" {
			responses = append(responses, r)
		} else if r.Kind == "reasoning_update" {
			updates = append(updates, r)
		} else if r.Role != "" || r.TurnID != "" || r.Kind == "token_count" || r.Kind == "compacted" {
			records = append(records, r)
		}
	}
	models := map[string]string{}
	spans, unallocated := codexSpans(store, id, linked, records, responses, models)
	resourceWarning := bindResponses(store, spans, records, responses)
	// A legacy input cohort or an unmeasured interval can authorize response
	// receipts, but must never fall back to timing-dependent usage counters.
	confirmed := spans[:0]
	for _, span := range spans {
		if span.ResponseOnly && len(span.Responses) == 0 {
			unallocated = append(unallocated, span.Evidence)
			continue
		}
		confirmed = append(confirmed, span)
	}
	spans = confirmed
	if err := prefix.Verify(ctx); err != nil {
		return err
	}
	reasoning := codexReasoning(store, id, linked, records, responses, updates, spans)
	if configOnly {
		return store.SaveNativeReasoning(ctx, id, cursor, reasoning)
	}
	if err := store.SaveCodexResources(ctx, id, cursor, spans, unallocated, models, reasoning); err != nil {
		return err
	}
	return resourceWarning
}
func codexSpans(store *activitystore.Store, id string, linked map[string]string, records, responses []ai.LocalActivityRecord, models ...map[string]string) ([]activitystore.InstructionSpan, []string) {
	records = orderedCodex(records)
	hasResponse := make(map[string]bool)
	for _, response := range responses {
		if response.Usage != nil {
			hasResponse[response.SessionID+"\x00"+response.TurnID] = true
		}
	}
	var events []activitysegment.Event
	for _, r := range records {
		events = append(events, activitysegment.Event{SourceID: id, SessionID: r.SessionID, Kind: r.Kind, Role: r.Role, TurnID: r.TurnID})
	}
	type run struct {
		start, at, first   int64
		users, receipts    int
		initial, lastUsage int64
		evidence           []string
	}
	turns := map[string]*run{}
	var out []activitystore.InstructionSpan
	var unallocated []string
	if len(models) > 0 {
		codexPrimaryModels(store, id, linked, records, models[0])
		for evidence := range models[0] {
			unallocated = append(unallocated, evidence)
		}
	}

	for i, event := range measuredSegments(events) {
		r := records[i]
		if (event.Status != "complete" && event.Status != "aborted") || r.SessionID == "" || r.OwnerID != "" && r.OwnerID != r.SessionID {
			continue
		}
		k := r.SessionID + "\x00" + event.TurnID
		if r.Kind == "task_started" {
			turns[k] = &run{start: r.Timestamp.UnixMilli(), first: r.Offset}
			continue
		}
		a := turns[k]
		if a == nil {
			continue
		}
		if r.Kind == "user_receipt" && r.TurnID == event.TurnID {
			a.receipts++
		}
		if r.Kind == "token_count" && r.Usage != nil {
			if r.Status == "initial-counter" && a.lastUsage == 0 {
				a.initial = r.Offset
			}
			a.lastUsage = r.Timestamp.UnixMilli()
		}
		// A Desktop envelope can include context alongside a real steer.
		// A native receipt for this exact message distinguishes it from
		// injected or restored context.
		if r.Role == "user" {
			ev := store.ScopedID("observation", id, strconv.FormatInt(r.Offset, 10), "message", "user")
			assigned := linked[ev] == store.ScopedID("session", "codex", r.SessionID)
			verifiedSteer := assigned && i+1 < len(records) && codexUserReceiptMatches(r, records[i+1], event.TurnID)
			if r.ContextOnly && !verifiedSteer {
				continue
			}
			a.users++
			if assigned {
				a.evidence = append(a.evidence, ev)
				a.at = r.Timestamp.UnixMilli()
				if r.TurnID != "" && r.TurnID != event.TurnID {
					a.users++
				}
			}
		}
		interrupted := r.Kind == "turn_aborted"
		verifiedAbort := interrupted && r.Status == "aborted" && a.start > 0 && a.at >= a.start && r.Timestamp.UnixMilli() >= max(a.at, a.lastUsage)
		if verifiedAbort {
			if d := r.DurationMS; d != nil {
				// Use the verified wall-clock boundaries. The native monotonic
				// value corroborates them without shifting existing operation IDs.
				wall := r.Timestamp.UnixMilli() - a.start
				verifiedAbort = *d >= 0 && *d >= wall-1000 && *d <= wall+1000
			}
		}
		if interrupted && a.lastUsage < a.at && !(verifiedAbort && r.DurationMS != nil) {
			continue
		}
		if (!interrupted && r.Kind != "task_complete") || len(a.evidence) == 0 {
			continue
		}
		end := r.Timestamp.UnixMilli()
		if a.at <= 0 || end < a.at {
			continue
		}
		var dependencies []string
		legacyCohort := a.users > 1 && a.receipts == 0 && hasResponse[k]
		if a.users > 1 && a.users == len(a.evidence) && (a.receipts == a.users || legacyCohort) {
			dependencies = a.evidence
			// Preserve each dependency across a verified append, including
			// messages that do not anchor the physical span.
			unallocated = append(unallocated, a.evidence[1:]...)
		} else if a.users > 1 {
			// Native completion seals the linked instructions. It cannot
			// allocate the whole turn to any one of them.
			unallocated = append(unallocated, a.evidence...)
			continue
		}
		basis := "event-turn"
		if a.start <= 0 || a.at < a.start {
			basis = "usage-only"
		} else if d := r.DurationMS; d != nil && !interrupted {
			// A bad monotonic duration does not invalidate authenticated
			// response receipts within the source-order operation envelope.
			if *d < 0 || *d > end || *d > end-a.start+1000 || *d < end-a.start-1000 {
				basis = "usage-only"
			} else {
				a.start = end - *d
				basis = "native-turn"
			}
		}
		if basis == "usage-only" {
			if !hasResponse[k] {
				continue
			}
			// The non-null database endpoint is only a receipt envelope
			// anchor and is never projected as an execution interval.
			a.start = end
		}
		out = append(out, activitystore.InstructionSpan{Dependencies: dependencies, InitialOrdinal: a.initial, Interrupted: interrupted, VerifiedAbort: verifiedAbort, Evidence: a.evidence[0], Start: a.start, End: end, First: a.first, Last: r.Offset, Basis: basis, ResponseOnly: legacyCohort || basis == "usage-only"})
	}
	return out, unallocated
}

// Use native turn context without requiring a complete execution interval.
// An explicit user receipt may prove a message's turn even when a prior
// lifecycle aborted or its terminal event was delayed.
func codexPrimaryModels(store *activitystore.Store, source string, linked map[string]string, records []ai.LocalActivityRecord, out map[string]string, efforts ...map[string]string) {
	put := func(evidence, model, effort string) {
		out[evidence] = model
		if len(efforts) != 0 {
			efforts[0][evidence] = effort
		}
	}
	type contextState struct {
		turn, model, effort string
		ambiguous           bool
		responded           bool
		withoutModel        []string
	}
	starts := map[string]int{}
	key := func(r ai.LocalActivityRecord) string { return r.SessionID + "\x00" + r.TurnID }
	for _, r := range records {
		if r.Kind == "task_started" {
			starts[key(r)]++
		}
	}
	active := map[string]*contextState{}
	for i, r := range records {
		if r.SessionID == "" || r.OwnerID != "" && r.OwnerID != r.SessionID {
			continue
		}
		state := active[r.SessionID]
		switch r.Kind {
		case "task_started":
			if starts[key(r)] != 1 {
				delete(active, r.SessionID)
			} else {
				active[r.SessionID] = &contextState{turn: r.TurnID, ambiguous: state != nil}
			}
			continue
		case "task_complete", "turn_aborted":
			if state != nil && r.TurnID == state.turn {
				delete(active, r.SessionID)
			}
			continue
		}
		if state == nil || r.TurnID != "" && r.TurnID != state.turn {
			continue
		}
		if r.Kind == "turn_context" {
			// Some formats flush the first model context after submitting
			// the user event. Never use a later context after the agent replied.
			if !state.responded && state.model == "" {
				for _, evidence := range state.withoutModel {
					put(evidence, r.Model, r.Effort)
				}
			}
			state.withoutModel = nil
			state.model, state.effort = r.Model, r.Effort
		}
		if r.Role == "assistant" || r.Kind == "token_count" {
			state.responded = true
		}
		if r.Role != "user" {
			continue
		}
		// A confirmed human reply may arrive in a context envelope. Require
		// the native UserMessage receipt before binding that envelope.
		if r.ContextOnly || state.ambiguous && r.TurnID == "" {
			if i+1 >= len(records) || !codexUserReceiptMatches(r, records[i+1], state.turn) {
				continue
			}
		}
		evidence := store.ScopedID("observation", source, strconv.FormatInt(r.Offset, 10), "message", "user")
		if linked[evidence] != store.ScopedID("session", "codex", r.SessionID) {
			continue
		}
		if state.model != "" {
			put(evidence, state.model, state.effort)
		} else if !state.responded {
			state.withoutModel = append(state.withoutModel, evidence)
		}
	}
}

func codexUserReceiptMatches(message, receipt ai.LocalActivityRecord, turn string) bool {
	return receipt.Kind == "user_receipt" && receipt.SessionID == message.SessionID &&
		receipt.TurnID == turn && message.NodeID != "" && receipt.NodeID == message.NodeID
}

// A response must be physically inside its own completed turn. Never
// infer ownership from adjacent timestamps or combine parallel streams.
func bindResponses(store *activitystore.Store, spans []activitystore.InstructionSpan, records, responses []ai.LocalActivityRecord) error {
	starts := map[int64]ai.LocalActivityRecord{}
	for _, r := range records {
		if r.Kind == "task_started" {
			starts[r.Offset] = r
		}
	}
	byTurn := map[string]*activitystore.InstructionSpan{}
	for i := range spans {
		s := &spans[i]
		r := starts[s.First]
		byTurn[r.TurnID] = s
	}
	seen := map[string]ai.LocalActivityRecord{}
	conflicting := map[string]bool{}
	for _, r := range responses {
		span := byTurn[r.TurnID]
		if span == nil || r.Offset <= span.First || r.Offset >= span.Last || r.SessionID != starts[span.First].SessionID {
			continue
		}
		if r.Usage == nil {
			conflicting[r.TurnID] = true
			continue
		}
		if prev, ok := seen[r.NativeKey]; ok {
			if prev.TurnID != r.TurnID || prev.Model != r.Model || !reflect.DeepEqual(prev.Usage, r.Usage) {
				conflicting[prev.TurnID], conflicting[r.TurnID] = true, true
			}
			continue
		}
		seen[r.NativeKey] = r
		u := r.Usage
		span.Responses = append(span.Responses, activitystore.CodexResponse{Model: r.Model, ID: store.ScopedID("codex-response", r.NativeKey), Input: u.Input, Cached: u.CachedInput, Write: u.CacheWrite, Output: u.Output, Reasoning: u.Reasoning})
	}
	if len(conflicting) != 0 {
		for turn := range conflicting {
			byTurn[turn].Responses = nil
		}
		return ErrNativeResourceDeferred
	}
	return nil
}

// Some reconstructed rollouts flush the previous completion on the next
// submission. Require an explicit receipt in the new turn and the adjacent
// physical message. A repeated text in another turn is not a locator.
func orderedCodex(input []ai.LocalActivityRecord) []ai.LocalActivityRecord {
	rs := append([]ai.LocalActivityRecord(nil), input...)
	legacy := map[string]bool{}
	for i := 1; i+1 < len(rs); i++ {
		start, receipt := rs[i], rs[i+1]
		if start.Kind != "task_started" || receipt.Kind != "user_receipt" || receipt.TurnID != start.TurnID || receipt.SessionID != start.SessionID || receipt.NodeID == "" {
			continue
		}
		j := i - 1
		if rs[j].Kind == "task_complete" || rs[j].Kind == "turn_aborted" {
			j--
		}
		if j < 0 {
			continue
		}
		msg := rs[j]
		if msg.Role != "user" || msg.SessionID != start.SessionID || msg.NodeID != receipt.NodeID || msg.Timestamp.After(start.Timestamp) || (msg.TurnID != "" && msg.TurnID != start.TurnID) {
			continue
		}
		if i > j+1 && rs[j+1].SessionID != start.SessionID {
			continue
		}
		copy(rs[j:i], rs[j+1:i+1])
		msg.Timestamp = start.Timestamp
		msg.TurnID = start.TurnID
		rs[i] = msg
		legacy[start.TurnID] = true
	}
	// For reconstructed turns use the final observed work as a lower
	// bound, never the delayed close. Keep real monotonic durations intact.
	var last ai.LocalActivityRecord
	for i, r := range rs {
		switch r.Kind {
		case "task_started", "turn_aborted":
			last = ai.LocalActivityRecord{}
		case "task_complete":
			if legacy[r.TurnID] && r.DurationMS == nil {
				if last.SessionID != r.SessionID || last.Timestamp.After(r.Timestamp) {
					rs[i].Kind, rs[i].Status = "turn_aborted", "reconstructed"
				} else {
					rs[i].Timestamp = last.Timestamp
				}
			}
			last = ai.LocalActivityRecord{}
		default:
			if r.Role == "assistant" || r.Kind == "token_count" {
				last = r
			}
		}
	}
	return rs
}

// A damaged lifecycle pair must not poison subsequent independent turns.
// Resume only after a terminal record and a new, unique, explicitly receipted
// turn. Overlapping or reused IDs remain unresolved.
func measuredSegments(events []activitysegment.Event) []activitysegment.Event {
	counts := map[string]int{}
	for _, e := range events {
		if e.Kind == "task_started" || e.Kind == "task_complete" || e.Kind == "turn_aborted" {
			counts[e.TurnID]++
		}
	}
	var out []activitysegment.Event
	begin := 0
	for i, e := range events {
		if i == 0 || e.Kind != "task_started" || counts[e.TurnID] != 2 {
			continue
		}
		prev := events[i-1].Kind
		if prev != "task_complete" && prev != "turn_aborted" {
			continue
		}
		for _, r := range events[i+1:] {
			if r.Kind == "task_started" || r.Kind == "task_complete" || r.Kind == "turn_aborted" {
				break
			}
			if r.Kind == "user_receipt" && r.TurnID == e.TurnID && r.SessionID == e.SessionID {
				out = append(out, activitysegment.Codex(events[begin:i])...)
				begin = i
				break
			}
		}
	}
	out = append(out, activitysegment.Codex(events[begin:])...)
	for i, r := range out {
		if counts[r.TurnID] != 2 {
			out[i].Status = "conflict"
		}
	}
	return out
}
