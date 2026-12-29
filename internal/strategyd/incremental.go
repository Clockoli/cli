package strategyd

import (
	"errors"
	"fmt"
	"sort"
)

// PrepareIncremental uses the frozen Strategy D wire while selecting only the
// native evidence IDs explicitly due for classification. Earlier turns in the
// same logical session are context, never another evaluation case. The caller
// must supply records and native titles as they were known at asOf.
func PrepareIncremental(events []Event, records []Record, selected map[string]bool, start, asOf int64, depth int, anchors ...map[string]Event) (Plan, error) {
	p := Plan{Events: map[string]Event{}, ContextEvents: map[string]Event{}, Withheld: []string{}, WithheldContext: []string{}, Reduced: map[string]Reduction{}}
	if start >= asOf || depth < 0 || depth > 1000 {
		return p, errors.New("invalid incremental window or context depth")
	}
	visible := make([]Record, 0, len(records))
	for _, r := range records {
		if r.Known > asOf || r.Start >= asOf {
			continue
		}
		if r.End > asOf {
			r.End = asOf
		}
		visible = append(visible, r)
	}
	var body []byte
	var err error
	p.Keys, body, err = catalog(visible, start, asOf)
	if err != nil {
		return p, err
	}
	if len(selected) == 0 {
		return p, nil
	}
	events = append([]Event(nil), events...)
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
	type key struct{ agent, root string }
	bySession := map[key][]Event{}
	first := map[key]int64{}
	var order []key
	seen := map[string]bool{}
	for _, e := range events {
		if e.At >= asOf || e.Excluded {
			continue
		}
		if e.Evidence == "" || e.Root == "" || seen[e.Evidence] {
			return p, errors.New("invalid or duplicate native identity")
		}
		seen[e.Evidence] = true
		k := key{e.Agent, e.Root}
		if _, ok := bySession[k]; !ok {
			order = append(order, k)
		}
		bySession[k] = append(bySession[k], e)
		if selected[e.Evidence] && !e.ContextOnly {
			if _, ok := first[k]; !ok {
				first[k] = e.At
			}
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, aok := first[order[i]]
		b, bok := first[order[j]]
		if !aok {
			return false
		}
		return !bok || a < b
	})
	var sessions []Session
	for _, k := range order {
		var history []Event
		var current *Session
		flush := func() {
			if current != nil {
				sessions = append(sessions, *current)
				current = nil
			}
		}
		for _, e := range bySession[k] {
			if !selected[e.Evidence] || e.ContextOnly {
				flush()
			} else {
				if current == nil {
					current = &Session{ID: fmt.Sprint("S", len(sessions)+1), Titles: append([]string(nil), e.Titles...), Context: []Turn{}}
					addContext := func(h Event) {
						id := fmt.Sprint("H", len(p.ContextEvents)+1)
						current.Context = append(current.Context, Turn{id, h.At, h.Text})
						p.ContextEvents[id] = h
					}
					if len(anchors) > 0 {
						anchor := anchors[0][e.Evidence]
						if anchor.At < e.At && anchor.Root == e.Root && anchor.Agent == e.Agent &&
							(len(history) == 0 || anchor.At < history[0].At) {
							addContext(anchor)
						}
					}
					for _, h := range history {
						addContext(h)
					}
				}
				id := fmt.Sprint("Q", len(p.Events)+1)
				p.Events[id] = e
				current.Evaluate = append(current.Evaluate, Turn{id, e.At, e.Text})
			}
			if depth > 0 {
				history = append(history, e)
				if len(history) > depth {
					history = history[len(history)-depth:]
				}
			}
		}
		flush()
	}
	if len(p.Events) != len(selected) {
		return p, errors.New("selected native instruction unavailable at processing point")
	}
	if len(p.Keys) == 0 {
		return p, nil
	}
	limit := packetByteLimit - len(Prefix())
	sessions = reduceOversized(body, sessions, limit, &p)
	p.Packets, err = pack(body, sessions, limit)
	return p, err
}
