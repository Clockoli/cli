package clockoli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	d "github.com/Clockoli/cli/internal/strategyd"
	"github.com/Clockoli/cli/pkg/ai"
)

// strategyAutomaticNative reuses the ordinary collector's complete cursors
// and the persistent native source mapper. A partial source is deferred without
// hiding independent complete agents. Text remains ephemeral in this process.
func strategyAutomaticNative(ctx context.Context, store *activitystore.Store, root string, collected collectionReport, selected map[string]bool, windowStart, asOf time.Time) ([]d.Event, int, error) {
	allowed, deferred, err := automaticSelectedCursors(ctx, root, collected, selected)
	if err != nil {
		return nil, deferred, err
	}
	projectionStart := windowStart.Add(-72 * time.Hour)
	from, to := projectionStart.UTC().Format("2006-01-02T15:04:05.000Z"), asOf.UTC().Format("2006-01-02T15:04:05.000Z")
	mapCtx, cancel := context.WithTimeout(ctx, automaticSourceMapDeadline)
	defer cancel()
	mapRoot := filepath.Join(root, "strategy-d-map")
	// Reuse the mapper's durable aged rotation. Without a completion callback
	// its limit would repeatedly select the same first 32 source paths.
	unfinished := func(attributionsource.Entry) (bool, error) { return false, nil }
	inventory, extra, err := automaticSelectedSourceMapCursorProgress(mapCtx, "", automaticSourceMapWorkLimit, selected, 32, allowed, 0, unfinished, mapRoot, from, to)
	if err != nil {
		return nil, deferred + extra, err
	}
	deferred += extra
	keyPath := filepath.Join(root, "alias.key")
	if err := attributionPrivateKey(keyPath); err != nil {
		return nil, deferred, err
	}
	key, err := os.ReadFile(keyPath)
	if err != nil || len(key) != 32 {
		return nil, deferred, errors.New("private native identity key unavailable")
	}
	var events []d.Event
	if len(inventory) > 0 {
		ids := make([]string, 0, len(inventory))
		for id := range inventory {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			one := map[string]attributionsource.Entry{id: inventory[id]}
			extracted, e := attributionsource.Extract(ctx, attributionsource.ExtractConfig{Sources: one, IdentityKey: key, CohortStartUTC: from, CutoffUTC: to})
			if e != nil {
				deferred++
				continue
			}
			more, e := strategyIncrementalEvents(ctx, store, extracted, one, windowStart, asOf)
			if e != nil {
				deferred++
				continue
			}
			events = append(events, more...)
		}
	}
	if selected["hermes"] {
		sources, e := ai.LocalHermesSQLiteSources(ctx)
		if e != nil {
			deferred++
			return events, deferred, nil
		}
		for _, source := range sources {
			if !allowed["hermes\x00"+source.Path] {
				continue
			}
			batches, _, e := automaticHermesEntries(ctx, source.Path, AttributionRunPreparation{CohortStartUTC: from, CutoffUTC: to}, nil)
			if e != nil {
				deferred++
				continue
			}
			for _, batch := range batches {
				more, e := strategyIncrementalEvents(ctx, store, attributionsource.Extraction{}, batch, windowStart, asOf)
				if e != nil {
					deferred++
					continue
				}
				events = append(events, more...)
			}
		}
	}
	// Selected Hermes lineages can share an ancestor. Retain its first native
	// observation only when every projected copy is byte-identical.
	seen := map[string]d.Event{}
	unique := make([]d.Event, 0, len(events))
	for _, event := range events {
		if prior, ok := seen[event.Evidence]; ok {
			if prior.Agent != event.Agent || prior.Root != event.Root || prior.At != event.At || prior.Text != event.Text {
				return nil, deferred, errors.New("inconsistent native lineage projection")
			}
			continue
		}
		seen[event.Evidence] = event
		unique = append(unique, event)
	}
	return unique, deferred, nil
}
