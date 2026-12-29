//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"slices"
	"strconv"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/agentrecord"
	"github.com/Clockoli/cli/pkg/ai"
)

func codexReasoning(store *activitystore.Store, source string, linked map[string]string, records, responses, updates []ai.LocalActivityRecord, spans []activitystore.InstructionSpan) []activitystore.NativeReasoning {
	rows := make([]activitystore.NativeReasoning, 0)
	models, efforts := map[string]string{}, map[string]string{}
	codexPrimaryModels(store, source, linked, orderedCodex(records), models, efforts)
	for evidence, model := range models {
		rows = addReasoning(rows, "request", evidence, model, efforts[evidence], agentrecord.TurnContext)
	}
	starts := map[int64]ai.LocalActivityRecord{}
	contexts := map[string][]ai.LocalActivityRecord{}
	firstResponse := map[string]int64{}
	key := func(r ai.LocalActivityRecord) string { return r.SessionID + "\x00" + r.TurnID }
	for _, r := range records {
		switch r.Kind {
		case "task_started":
			starts[r.Offset] = r
		case "turn_context":
			contexts[key(r)] = append(contexts[key(r)], r)
		}
	}
	for _, r := range responses {
		k := key(r)
		if firstResponse[k] == 0 || r.Offset < firstResponse[k] {
			firstResponse[k] = r.Offset
		}
	}
	for _, span := range spans {
		start := starts[span.First]
		k := key(start)
		model, effort := codexSpanConfiguration(start, span.Last, firstResponse[k], contexts[k], updates)
		if effort == "" || len(span.Responses) == 0 {
			continue
		}
		allModelsProven := true
		for _, receipt := range span.Responses {
			if receipt.Model != model {
				allModelsProven = false
				continue
			}
			rows = addReasoning(rows, "usage", receipt.ID, model, effort, agentrecord.TurnContext)
		}
		if allModelsProven && !span.ResponseOnly && (!span.Interrupted || span.VerifiedAbort) {
			op := store.ScopedID("instruction", source, span.Evidence, strconv.FormatInt(span.Start, 10))
			rows = addReasoning(rows, "operation", op, model, effort, agentrecord.TurnContext)
		}
	}
	return rows
}

func codexSpanConfiguration(start ai.LocalActivityRecord, end, firstResponse int64, contexts, updates []ai.LocalActivityRecord) (string, string) {
	if firstResponse <= start.Offset || firstResponse >= end || start.OwnerID != "" && start.OwnerID != start.SessionID {
		return "", ""
	}
	var model, effort string
	for _, r := range contexts {
		if r.Offset < start.Offset || r.Offset >= end {
			continue
		}
		if model == "" {
			if r.Offset >= firstResponse || r.Model == "" || r.Effort == "" {
				return "", ""
			}
			model, effort = r.Model, r.Effort
		}
		if r.Model != model || r.Effort != effort {
			return "", ""
		}
	}
	if effort == "" {
		return "", ""
	}
	at := func(offset int64) int {
		i, _ := slices.BinarySearchFunc(updates, offset, func(r ai.LocalActivityRecord, n int64) int {
			if r.Offset < n {
				return -1
			}
			if r.Offset > n {
				return 1
			}
			return 0
		})
		return i
	}
	for _, r := range updates[at(start.Offset):at(end)] {
		if r.SessionID == start.SessionID && (r.TurnID == "" || r.TurnID == start.TurnID) &&
			(r.Model != "" && r.Model != model || r.Effort != "" && r.Effort != effort) {
			return "", ""
		}
	}
	return model, effort
}
