package attributionparity

import (
	"strings"
	"time"
)

// The preceding completed user request independently identifies an
// authorized PR. The run must confirm exactly that PR. Neither same-thread
// context nor the current head branch can establish the association alone.
func verifiedActionOffers(rows map[string]activity, offers map[string]map[string]any, tasks map[string]any, h ContinuationContext) {
	if h.ConfirmRun == nil || len(h.Actions) == 0 {
		return
	}
	for _, a := range sortedKeys(rows) {
		r := rows[a]
		link := h.Actions[r.Event]
		prev := stringsJSON(r.Prior)
		if link == "" || len(prev) == 0 || r.Agent != "codex" || r.Status != "completed" || r.Logical == "" || len(offers[a]) > 0 || r.Partial != 0 {
			continue
		}
		alias := prev[len(prev)-1]
		prior := rows[alias]
		gap := parseTime(r.UTC).Sub(parseTime(prior.UTC))
		if prior.Agent != r.Agent || prior.Logical != r.Logical || prior.Status != "completed" || gap <= 0 || gap > 24*time.Hour || prior.Repository != r.Repository || r.Turn.Valid && prior.Turn == r.Turn {
			continue
		}
		task := h.Tasks[alias]
		if len(offers[alias]) == 1 {
			for id, raw := range offers[alias] {
				o := raw.(map[string]any)
				if o["status"] == "deterministic" && o["evidence"] != "verified_actions_run" {
					if task != "" && task != id {
						task = ""
					} else {
						task = id
					}
				}
			}
		}
		info, ok := tasks[task].(map[string]any)
		if !ok || task == "" {
			continue
		}
		u, _ := info["canonical_url"].(string)
		base, _, ok := strings.Cut(u, "/pull/")
		if !ok || !strings.HasPrefix(strings.ToLower(link), strings.ToLower(base)+"/actions/runs/") {
			continue
		}
		sha := h.ConfirmRun(link, u)
		if sha == "" {
			continue
		}
		offers[a] = map[string]any{task: map[string]any{"status": "deterministic", "rank": 1, "score": 1.0, "evidence": "verified_actions_run", "predecessor": alias, "head_sha": sha}}
	}
}
