package activitycollect

import (
	"context"
	"errors"
	"strconv"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/agentrecord"
	"github.com/Clockoli/cli/pkg/ai"
)

// CollectClaudeReasoning projects configuration only. It uses the same
// authenticated source boundary and native message IDs as usage collection.
func CollectClaudeReasoning(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, id string, committed activitystore.CursorState) error {
	if source.Harness != "claude" || committed.Offset != committed.SourceSize || committed.Status != "complete" {
		return activitystore.ErrConflict
	}
	if current, err := store.NativeReasoningCurrent(ctx, id, committed); current || err != nil {
		return err
	}
	var cursor ai.ClockoliJSONLCursor
	var records []ai.LocalActivityRecord
	for cursor.Offset < committed.Offset {
		page, err := ai.ReadClaudeReasoningPage(ctx, source, cursor)
		if err != nil && !errors.Is(err, ai.ErrClockoliJSONLBudget) {
			return err
		}
		if page.Cursor.Offset <= cursor.Offset || page.Cursor.SourceID != committed.SourceIdentity || page.Cursor.SourceSize != committed.SourceSize {
			return activitystore.ErrConflict
		}
		records = append(records, page.Records...)
		cursor = page.Cursor
	}
	if cursor != jsonlCursor(committed) {
		return activitystore.ErrConflict
	}
	return store.SaveNativeReasoning(ctx, id, committed, claudeReasoning(store, id, records))
}

func claudeReasoning(store *activitystore.Store, id string, records []ai.LocalActivityRecord) []activitystore.NativeReasoning {
	type key struct{ session, native string }
	type setting struct{ model, effort string }
	calls, messages := map[key]setting{}, map[key]setting{}
	conflicts, ambiguous := map[key]bool{}, map[key]bool{}
	rootForNode := map[key]key{}
	type turn struct {
		record                        ai.LocalActivityRecord
		primary, entire               setting
		started, incomplete, complete bool
	}
	turns := map[key]*turn{}
	for _, r := range records {
		if r.Kind != "api-request" {
			continue
		}
		k := key{r.SessionID, r.NativeKey}
		cfg := setting{r.Model, r.Effort}
		if old, found := calls[k]; found && old != cfg {
			conflicts[k] = true
		}
		calls[k] = cfg
	}
	for _, r := range records {
		parent := key{r.SessionID, r.TurnID}
		if r.Kind == "message" && r.Role == "user" && r.TurnID != "" {
			if turns[parent] != nil {
				ambiguous[parent] = true
			} else {
				rootForNode[parent] = parent
				turns[parent] = &turn{record: r}
			}
			continue
		}
		if (r.Kind != "lineage" && (r.Kind != "message" || r.Role != "assistant" && r.Role != "tool")) || r.NodeID == "" {
			continue
		}
		root, owned := rootForNode[parent]
		if !owned {
			continue
		}
		t := turns[root]
		node := key{r.SessionID, r.NodeID}
		if old, exists := rootForNode[node]; exists && old != root {
			ambiguous[old], ambiguous[root] = true, true
			continue
		}
		rootForNode[node] = root
		if r.Role != "assistant" || r.NativeKey == "" {
			continue
		}
		call := key{r.SessionID, r.RequestRef}
		cfg := calls[call]
		if conflicts[call] || cfg.model != r.Model || cfg.effort == "" {
			cfg = setting{}
		}
		if !t.started {
			t.started = true
			t.primary, t.entire = cfg, cfg
		}
		t.incomplete = t.incomplete || cfg.effort == "" || cfg != t.entire
		t.complete = t.complete || r.CompletedMS > 0
		msg := key{r.SessionID, r.NativeKey}
		if old, seen := messages[msg]; seen && old != cfg {
			messages[msg] = setting{}
		} else {
			messages[msg] = cfg
		}
	}
	var out []activitystore.NativeReasoning
	for k, t := range turns {
		if ambiguous[k] {
			continue
		}
		r := t.record
		ev := store.ScopedID("observation", id, strconv.FormatInt(r.Offset, 10), "message", "user")
		out = addReasoning(out, "request", ev, t.primary.model, t.primary.effort, agentrecord.APIRequest)
		if t.complete && !t.incomplete {
			op := store.ScopedID("turn", "claude", k.session, k.native)
			out = addReasoning(out, "operation", op, t.entire.model, t.entire.effort, agentrecord.APIRequest)
		}
	}
	for k, cfg := range messages {
		usage := store.ScopedID("usage-message", id, k.session, k.native)
		out = addReasoning(out, "usage", usage, cfg.model, cfg.effort, agentrecord.APIRequest)
	}
	return out
}

func addReasoning(rows []activitystore.NativeReasoning, kind, identity, model, effort, evidence string) []activitystore.NativeReasoning {
	config := agentrecord.ReasoningConfig{Evidence: evidence, Effort: effort}
	if agentrecord.ValidModel(model) && config.Valid() {
		return append(rows, activitystore.NativeReasoning{Kind: kind, Identity: identity, Model: model, Config: config})
	}
	return rows
}
