package attributionparity

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Opt-in offline only. Expand the existing model shortlist on the exact
// inputs already admitted to task retrieval. Never write a decision.
func segmentOffers(db *sql.DB, h ContinuationContext, records map[string]activity, retrieval map[string]any, offers map[string]map[string]any, context map[string]continuationEvidence) error {
	if h.SegmentMode != "past" && h.SegmentMode != "historical" {
		return fmt.Errorf("invalid contextual mode")
	}
	containers, e := desktopTurns(db, h.DesktopFolders)
	if e != nil {
		return e
	}
	tasks := retrieval["tasks"].(map[string]any)
	projects := map[string]string{}
	for _, raw := range tasks {
		registerProject(projects, raw.(map[string]any)["canonical_url"].(string))
	}
	var turns []*turnEvidence
	index := map[string]*turnEvidence{}
	for alias, r := range records {
		// Background completion envelopes are not independent instructions.
		if strings.HasPrefix(strings.ToLower(directText(r)), "[important:") && strings.Contains(strings.ToLower(directText(r)), "background subagent") {
			delete(offers, alias)
			delete(context, alias)
		}
		a := newTurn(r, offers[alias])
		resolveContainer(a, containers[alias], projects)
		index[alias] = a
		turns = append(turns, a)
	}
	for id, raw := range tasks {
		task := raw.(map[string]any)
		kept := stringSet(task["offers"].(map[string][]string)["200"])
		var starts []time.Time
		for _, iv := range h.segmentTasks[id].Intervals {
			if t := parseTime(iv.Start); !t.IsZero() {
				starts = append(starts, t)
			}
		}
		for _, r := range task["ranked_all"].([]map[string]any) {
			alias := r["activity_alias"].(string)
			a := index[alias]
			if !kept[alias] || a == nil || !a.Safe {
				continue
			}
			related := r["repository_hint"].(bool)
			if !related && a.Project == "" {
				continue
			}
			c := cue{Score: r["score"].(float64), Rank: r["rank"].(int), Related: related, Explicit: r["explicit_reference"].(bool)}
			for _, st := range starts {
				if st.Before(a.Time) && a.Time.Sub(st) < 7*24*time.Hour {
					c.Near = true
					break
				}
			}
			a.consider(id, task, c)
		}
	}
	orderTurns(turns)
	for i, a := range turns {
		alias := a.Row.Alias
		p := segmentPolicy{Width: 12, Hybrid: true, Relax: true}
		extra := p.expand(turns, i)
		if h.SegmentMode == "historical" {
			p.Later = true
			extra = append(extra, p.expand(turns, i)...)
		}
		for _, x := range extra {
			if len(offers[alias]) >= 4 || offers[alias][x.Task] != nil {
				continue
			}
			if offers[alias] == nil {
				offers[alias] = map[string]any{}
			}
			offers[alias][x.Task] = map[string]any{"status": "model_candidate", "evidence": "segment_candidate", "rank": x.Rank, "score": x.Score, "anchor": x.From, "depth": x.Depth}
			// Later evidence affects retrieval only. Never mislabel it as preceding.
			if x.Depth > 0 && context[alias].task == "" {
				seed := index[x.From]
				if seed != nil && seed.Safe && SafeLocalInput(seed.Excerpt) && seed.Excerpt != "" {
					context[alias] = continuationEvidence{task: x.Task, previous: seed.Excerpt}
				}
			}
		}
	}
	return nil
}

// Typed identity fields can survive password, path and URL redaction. Mask
// both labelled values and standalone account handles in experimental drafts.
var accountField = regexp.MustCompile(`(?i)(?:\b(?:login|username|user[ _-]?id|actor[ _-]?(?:id|identity)|account[ _-]?id|git(?:hub|lab))\s*[:=]\s*["']?[^\s,;"']+|(?:^|\s)@[a-z0-9][\w.-]+)`)

func segmentText(s string) string {
	return accountField.ReplaceAllString(scrubGeneral(s), " [account omitted]")
}
