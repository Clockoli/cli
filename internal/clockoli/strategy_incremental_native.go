package clockoli

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	d "github.com/Clockoli/cli/internal/strategyd"
	"github.com/Clockoli/cli/pkg/ai"
)

// strategyAutomaticNative projects the ordinary collector's committed records.
// The uncollected suffix is outside the attribution pass. A source with
// unverifiable evidence is deferred independently. Text stays in memory.
func strategyAutomaticNative(ctx context.Context, store *activitystore.Store, root string, collected collectionReport, selected map[string]bool, windowStart, asOf time.Time) ([]d.Event, map[string]committedMatchingInput, int, error) {
	prefixes := map[string]committedMatchingInput{}
	allowed, deferred, err := automaticCollectMatchingInputs(ctx, root, collected, selected, prefixes)
	if err != nil {
		return nil, nil, deferred, err
	}
	projectionStart := windowStart.Add(-72 * time.Hour)
	from, to := projectionStart.UTC().Format("2006-01-02T15:04:05.000Z"), asOf.UTC().Format("2006-01-02T15:04:05.000Z")
	mapCtx, cancel := context.WithTimeout(ctx, automaticSourceMapDeadline)
	defer cancel()
	inventory := map[string]attributionsource.Entry{}
	verified := map[string]committedMatchingInput{}
	// Work on recent collected user observations first. The bound comes from
	// the matching input, not from the current physical EOF.
	priorities, err := recentCommittedSources(ctx, root, projectionStart, asOf)
	if err != nil {
		return nil, nil, deferred, err
	}
	var sources []ai.LocalActivitySource
	for k, input := range prefixes {
		if priorities[input.id] != 0 {
			agent, path, _ := strings.Cut(k, "\x00")
			sources = append(sources, ai.LocalActivitySource{Harness: agent, Type: "jsonl", Path: path})
		}
	}
	sort.Slice(sources, func(i, j int) bool {
		a, b := sources[i], sources[j]
		x, y := priorities[prefixes[a.Harness+"\x00"+a.Path].id], priorities[prefixes[b.Harness+"\x00"+b.Path].id]
		if x != y {
			return x > y
		}
		return a.Path < b.Path
	})
	if len(sources) > 1 {
		mapRoot := filepath.Join(root, "strategy-d-map")
		if err := automaticMapRoot(mapRoot); err != nil {
			return nil, nil, deferred, err
		}
		sources, err = automaticMapAgedRotation(mapRoot, sources)
		if err != nil {
			return nil, nil, deferred, err
		}
	}
	var mappingOrder []string
	remaining := automaticSourceMapWorkLimit
	for _, source := range sources {
		input := prefixes[source.Harness+"\x00"+source.Path]
		// The byte allowance limits additional sources. The first slot can
		// stream a large prefix within the mapping deadline.
		if len(inventory) >= 32 || len(inventory) > 0 && input.prefix.Offset() > remaining {
			deferred++
			continue
		}
		agent, path := source.Harness, source.Path
		alias := automaticSourceAlias(agent, path)
		inventory[alias] = attributionsource.Entry{Agent: agent, SourcePath: path, Prefix: input.prefix}
		input.path, input.agent = path, agent
		mappingOrder = append(mappingOrder, alias)
		verified[alias] = input
		remaining -= input.prefix.Offset()
	}
	keyPath := filepath.Join(root, "alias.key")
	if err := attributionPrivateKey(keyPath); err != nil {
		return nil, nil, deferred, err
	}
	key, err := os.ReadFile(keyPath)
	if err != nil || len(key) != 32 {
		return nil, nil, deferred, errors.New("private native identity key unavailable")
	}
	var events []d.Event
	for _, id := range mappingOrder {
		one := map[string]attributionsource.Entry{id: inventory[id]}
		extracted, e := attributionsource.Extract(mapCtx, attributionsource.ExtractConfig{Sources: one, IdentityKey: key, CohortStartUTC: from, CutoffUTC: to})
		if e != nil {
			delete(verified, id)
			deferred++
			continue
		}
		more, e := strategyIncrementalEvents(ctx, store, extracted, one, windowStart, asOf)
		if e != nil {
			delete(verified, id)
			deferred++
			continue
		}
		events = append(events, more...)
	}
	if selected["hermes"] {
		sources, e := ai.LocalHermesSQLiteSources(ctx)
		if e != nil {
			deferred++
			return events, verified, deferred, nil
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
	type lineage struct{ agent, root string }
	conflicting := map[lineage]bool{}
	unique := make([]d.Event, 0, len(events))
	for _, event := range events {
		if prior, ok := seen[event.Evidence]; ok {
			if prior.Agent != event.Agent || prior.Root != event.Root || prior.At != event.At || prior.Text != event.Text {
				conflicting[lineage{prior.Agent, prior.Root}] = true
				conflicting[lineage{event.Agent, event.Root}] = true
			}
			continue
		}
		seen[event.Evidence] = event
		unique = append(unique, event)
	}
	accepted := unique[:0]
	for _, event := range unique {
		if !conflicting[lineage{event.Agent, event.Root}] {
			accepted = append(accepted, event)
		}
	}
	return accepted, verified, deferred + len(conflicting), nil
}

func recentCommittedSources(ctx context.Context, root string, from, to time.Time) (map[string]int64, error) {
	u := url.URL{Scheme: "file", Path: sqliteURIPath(filepath.Join(root, "activity.sqlite")), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT source_id, MAX(timestamp_ms) FROM observations
		WHERE role='user' AND timestamp_ms>=? AND timestamp_ms<? GROUP BY source_id`, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sources := map[string]int64{}
	for rows.Next() {
		var id string
		var latest int64
		if err := rows.Scan(&id, &latest); err != nil {
			return nil, err
		}
		sources[id] = latest
	}
	return sources, rows.Err()
}

type changedMatchingSource struct{ id string }

func (e changedMatchingSource) Error() string { return "committed matching source changed" }
func (e changedMatchingSource) Unwrap() error { return activitystore.ErrConflict }

func verifyCommittedInputs(ctx context.Context, store *activitystore.Store, inputs map[string]committedMatchingInput) error {
	for _, input := range inputs {
		current, found, err := store.Cursor(ctx, input.id)
		if err != nil {
			return err
		}
		if !found || current != input.cursor {
			return changedMatchingSource{id: input.id}
		}
		if err := input.prefix.Verify(ctx); err != nil {
			if errors.Is(err, ai.ErrCommittedJSONLChanged) {
				return changedMatchingSource{id: input.id}
			}
			return err
		}
	}
	return nil
}
