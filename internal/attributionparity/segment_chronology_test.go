//go:build clockoli_real_eval

package attributionparity

import (
	"strings"
	"time"
)

// Chronological sensitivity run. Use a task only after its first observed
// start. No future document frequencies, retrospective edges or session titles.
// The snapshot does not version task text; catalog titles are held fixed.
func causalTurns(turns []*turnEvidence, tasks map[string]studyTask, manifest map[string]taskInfo) []*turnEvidence {
	out := make([]*turnEvidence, 0, len(turns))
	type description struct {
		title  map[string]bool
		starts []time.Time
	}
	meta := map[string]description{}
	for k, v := range tasks {
		d := description{title: words(v.Title)}
		for _, iv := range manifest[k].Intervals {
			if t := parseTime(iv.Start); !t.IsZero() {
				d.starts = append(d.starts, t)
			}
		}
		meta[k] = d
	}
	for _, a := range turns {
		item := *a
		item.Choices = nil
		item.Initial = nil
		item.Exact = nil
		item.Row.Title.Valid = false
		item.Row.Title.String = ""
		refs := stringSet(stringsJSON(a.Row.Refs))
		repo := strings.ToLower(value(a.Row.Repository))
		for id, v := range tasks {
			var last time.Time
			for _, st := range meta[id].starts {
				if st.Before(a.Time) && st.After(last) {
					last = st
				}
			}
			if last.IsZero() {
				continue
			}
			project := strings.Split(strings.ToLower(v.URL), "/")
			related := false
			if len(project) >= 5 {
				name := strings.TrimSuffix(project[4], "-issues")
				related = repo == name || repo == project[4] || repo == "manticore-"+name || repo == project[3]+"/"+name
			}
			c := cue{Near: a.Time.Sub(last) < 7*24*time.Hour, Explicit: refs[v.URL], Related: related}
			hits := intersection(a.Terms, meta[id].title)
			c.Score = 2*float64(hits) + 2/(1+a.Time.Sub(last).Hours()/24)
			if related {
				c.Score++
			}
			if c.Explicit {
				c.Score += 12
			}
			info := map[string]any{"canonical_url": v.URL, "title": v.Title}
			// Re-run the literal reference decision on the current input only.
			if c.Explicit && a.Row.Status != "aborted" && a.Row.Status != "incomplete" && a.Row.Status != "conflict" && safeInstruction(directText(a.Row)) && strings.HasPrefix(referenceDecision(directText(a.Row), v.URL, stringsJSON(a.Row.Refs), true), "direct_") && workCandidate(a.Row, info, map[string]any{"status": "deterministic"}) {
				item.Exact = append(item.Exact, id)
			}
			item.consider(id, info, c)
		}
		out = append(out, &item)
	}
	orderTurns(out)
	return out
}

func chronological(out *diagnostic, turns []*turnEvidence, i int) {
	a := turns[i]
	out.OnlineExact = a.Exact
	for _, c := range a.Choices {
		if len(out.Ranks["chron"]) < 10 {
			out.Ranks["chron"] = append(out.Ranks["chron"], c.ID)
		}
		if c.Adjacent {
			out.Scope = append(out.Scope, c.ID)
		}
		if c.Lexical && !c.Container && len(out.OnlineEligible) < 10 {
			out.OnlineEligible = append(out.OnlineEligible, c.ID)
		}
	}
	for name, p := range map[string]segmentPolicy{
		"chronC1": {Width: 1, Loose: true}, "chronC3": {Width: 3, Loose: true}, "chronC8": {Width: 8, Loose: true},
		"chronD": {Width: 8}, "chronE": {Width: 8, OnlyVerified: true}, "chronF": {Width: 12, Relax: true, Hybrid: true},
	} {
		out.Expansions[name] = p.expand(turns, i)
	}
	// Enumerate scope-compatible predecessors for separate warm use and
	// single-seed fault injection. Neither their targets nor results enter F.
	for j := i - 1; j >= 0 && i-j <= 12; j-- {
		p := turns[j]
		if cutSegment(p, turns[j+1], false) || subjectBreak(turns, j+1) || a.Time.Sub(p.Time) > 24*time.Hour {
			break
		}
		out.Previous = append(out.Previous, p.Row.Alias)
		if len(p.Exact) > 0 || p.Target != "" {
			break
		}
	}
}
