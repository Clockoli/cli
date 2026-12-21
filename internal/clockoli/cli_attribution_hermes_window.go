package clockoli

import (
	"context"
	"sort"
	"time"

	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

// Keep a lineage together so compression copies are resolved before ranking.
// Discovery order and completion depend on native inputs, never task scores.
func automaticHermesEntries(ctx context.Context, path string, c AttributionRunPreparation, p *automaticProgress) ([]map[string]attributionsource.Entry, int, error) {
	start, e := time.Parse(time.RFC3339Nano, c.CohortStartUTC)
	end, e2 := time.Parse(time.RFC3339Nano, c.CutoffUTC)
	if e != nil || e2 != nil {
		return nil, 0, errAutomaticSourceMap
	}
	entries := map[string]attributionsource.Entry{}
	e = ai.StreamHermesWindow(ctx, path, start, end, true, func(_ []ai.LocalHermesDateMessage, owners []ai.LocalHermesSessionRow) error {
		for _, o := range owners {
			entry := attributionsource.Entry{Agent: "hermes", SourcePath: path, NativeSessionID: o.ID}
			if p != nil {
				done, e := p.done(entry)
				if e != nil {
					return e
				}
				if done {
					continue
				}
			}
			entries[automaticSourceAlias("hermes", o.ID)] = entry
		}
		return nil
	})
	if e != nil || len(entries) == 0 {
		return nil, 0, e
	}
	inputs, e := attributionsource.ReadHermesInputs(ctx, path, c.CohortStartUTC, c.CutoffUTC, entries)
	if e != nil {
		return nil, 0, e
	}
	byRoot := map[string][]string{}
	latest := map[string]int64{}
	roots := []string{}
	for id, root := range inputs.Roots {
		if len(byRoot[root]) == 0 {
			roots = append(roots, root)
		}
		byRoot[root] = append(byRoot[root], id)
		for _, m := range inputs.Sessions[id] {
			if m.Millis > latest[root] {
				latest[root] = m.Millis
			}
		}
	}
	sort.Slice(roots, func(i, j int) bool {
		a, b := roots[i], roots[j]
		if latest[a] != latest[b] {
			return latest[a] > latest[b]
		}
		return a < b
	})
	var batches []map[string]attributionsource.Entry
	out := map[string]attributionsource.Entry{}
	n := 0
	for _, root := range roots {
		ids := byRoot[root]
		sort.Slice(ids, func(i, j int) bool { return inputs.Sessions[ids[i]][0].Row < inputs.Sessions[ids[j]][0].Row })
		// Pack complete small lineages together before splitting any
		// oversize lineage at the existing native session boundary.
		size := 0
		for _, id := range ids {
			size += len(inputs.Sessions[id])
		}
		if n > 0 && n+size > 120 {
			batches = append(batches, out)
			out = map[string]attributionsource.Entry{}
			n = 0
		}
		for _, id := range ids {
			if n > 0 && n+len(inputs.Sessions[id]) > 120 {
				batches = append(batches, out)
				out = map[string]attributionsource.Entry{}
				n = 0
			}
			key := automaticSourceAlias("hermes", id)
			out[key] = entries[key]
			n += len(inputs.Sessions[id])
		}
	}
	if len(out) > 0 {
		batches = append(batches, out)
	}
	return batches, len(entries), nil
}
