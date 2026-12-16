//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"context"
	"errors"
	"github.com/Clockoli/cli/internal/activitysegment"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
	"math"
	"reflect"
	"strconv"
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
	if e != nil || !ok || cursor.Status != "complete" {
		return activitystore.ErrConflict
	}
	linked, e := store.LinkedRequests(ctx, id, cursor.Generation, 0, math.MaxInt64)
	if e != nil || len(linked) == 0 {
		return e
	}
	source := ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}
	if cursor.Offset != cursor.SourceSize {
		return activitystore.ErrConflict
	}
	var prev ai.ClockoliJSONLCursor
	var records, responses []ai.LocalActivityRecord
	for prev.Offset < cursor.Offset {
		page, err := ai.ReadCodexCommittedPage(ctx, source, prev, cursor.Offset)
		if err != nil && !errors.Is(err, ai.ErrClockoliJSONLBudget) {
			return err
		}
		if page.Reset || page.Cursor.Offset <= prev.Offset || page.Cursor.Offset > cursor.Offset {
			return activitystore.ErrConflict
		}
		prev = page.Cursor
		for _, r := range page.Records {
			if r.Kind == "token_usage_record" {
				responses = append(responses, r)
			} else if r.Role == "user" || r.TurnID != "" {
				records = append(records, r)
			}
		}
	}
	if prev.PrefixSHA256 != cursor.Fingerprint {
		return activitystore.ErrConflict
	}
	spans, unallocated := codexSpans(store, id, linked, records)
	if err := bindResponses(store, spans, records, responses); err != nil {
		return err
	}
	return store.SaveInstructionSpans(ctx, id, cursor, spans, unallocated...)
}
func codexSpans(store *activitystore.Store, id string, linked map[string]string, records []ai.LocalActivityRecord) ([]activitystore.InstructionSpan, []string) {
	var events []activitysegment.Event
	for _, r := range records {
		events = append(events, activitysegment.Event{SourceID: id, SessionID: r.SessionID, Kind: r.Kind, Role: r.Role, TurnID: r.TurnID})
	}
	type run struct {
		start, at, first int64
		users            int
		evidence         []string
	}
	turns := map[string]*run{}
	var out []activitystore.InstructionSpan
	var unallocated []string
	for i, event := range activitysegment.Codex(events) {
		r := records[i]
		if event.Status != "complete" || r.SessionID == "" || r.OwnerID != "" && r.OwnerID != r.SessionID {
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
		if r.Role == "user" && !r.ContextOnly {
			a.users++
			ev := store.ScopedID("observation", id, strconv.FormatInt(r.Offset, 10), "message", "user")
			if linked[ev] == store.ScopedID("session", "codex", r.SessionID) {
				a.evidence = append(a.evidence, ev)
				a.at = r.Timestamp.UnixMilli()
			}
		}
		if r.Kind != "task_complete" || len(a.evidence) == 0 {
			continue
		}
		end := r.Timestamp.UnixMilli()
		if a.start <= 0 || a.at < a.start || end < a.at {
			continue
		}
		if a.users > 1 {
			// Native completion seals the linked instructions. It cannot
			// allocate the whole turn to any one of them.
			unallocated = append(unallocated, a.evidence...)
			continue
		}
		basis := "event-turn"
		if d := r.DurationMS; d != nil {
			// The wall timestamp and monotonic native duration may differ slightly.
			if *d < 0 || *d > end || *d > end-a.start+1000 || *d < end-a.start-1000 {
				continue
			}
			a.start = end - *d
			basis = "native-turn"
		}
		out = append(out, activitystore.InstructionSpan{Evidence: a.evidence[0], Start: a.start, End: end, First: a.first, Last: r.Offset, Basis: basis})
	}
	return out, unallocated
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
	for _, r := range responses {
		span := byTurn[r.TurnID]
		if span == nil || r.Offset <= span.First || r.Offset >= span.Last || r.SessionID != starts[span.First].SessionID {
			continue
		}
		if prev, ok := seen[r.NativeKey]; ok {
			if prev.TurnID != r.TurnID || prev.Model != r.Model || !reflect.DeepEqual(prev.Usage, r.Usage) {
				return activitystore.ErrConflict
			}
			continue
		}
		seen[r.NativeKey] = r
		u := r.Usage
		span.Responses = append(span.Responses, activitystore.CodexResponse{Model: r.Model, ID: store.ScopedID("codex-response", r.NativeKey), Input: u.Input, Cached: u.CachedInput, Write: u.CacheWrite, Output: u.Output, Reasoning: u.Reasoning})
	}
	return nil
}
