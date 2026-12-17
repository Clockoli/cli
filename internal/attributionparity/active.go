package attributionparity

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

// Scope is evaluated before contextual expansion. No predicted label is
// carried across requests. An ambiguous project basename grants nothing.
func activeOffers(rows map[string]activity, offers map[string]map[string]any, tasks map[string]any, context map[string]continuationEvidence, catalog map[string]taskInfo, start, end time.Time, veto *regexp.Regexp) {
	owners := map[string]string{}
	active := map[string]string{}
	for key, task := range catalog {
		parts := strings.Split(strings.ToLower(task.URL), "/")
		if len(parts) != 7 || parts[0] != "https:" || parts[2] != "github.com" || parts[3] == "" {
			continue
		}
		repo := strings.TrimSuffix(parts[4], "-issues")
		if owner, ok := owners[repo]; ok && owner != parts[3] {
			owners[repo] = ""
		} else {
			owners[repo] = parts[3]
		}
		info, ok := tasks[key].(map[string]any)
		title, _ := info["title"].(string)
		if !ok || info["canonical_url"] != task.URL || title == "" || veto != nil && veto.MatchString(title) {
			continue
		}
		for _, v := range task.Intervals {
			lo, hi := parseTime(v.Start), parseTime(v.End)
			if !lo.IsZero() && lo.Before(hi) && lo.Before(end) && hi.After(start) {
				active[key] = repo
				break
			}
		}
	}
	ids := sortedKeys(rows)
	sort.SliceStable(ids, func(i, j int) bool { return rows[ids[i]].UTC < rows[ids[j]].UTC })
	type stream struct{ agent, session string }
	previous := map[stream]string{}
	for _, id := range ids {
		r := rows[id]
		switch r.Agent {
		case "codex", "hermes", "claude", "opencode":
		default:
			continue
		}
		streamID := stream{r.Agent, r.Logical}
		last := previous[streamID]
		delete(previous, streamID)
		direct := false
		for _, v := range offers[id] {
			if v.(map[string]any)["status"] == "deterministic" {
				direct = true
			}
		}
		if veto != nil && (veto.MatchString(r.UTC) || veto.MatchString(directText(r))) {
			delete(offers, id)
			delete(context, id)
			continue
		}
		if direct {
			continue
		}
		delete(offers, id)
		delete(context, id)
		text := directText(r)
		if r.Partial != 0 || r.Status == "incomplete" || r.Status == "aborted" || r.Status == "conflict" || !safeInstruction(text) || !SafeLocalInput(text) || privateAside.MatchString(text) || recognizableSecret.MatchString(text) || opaqueValue.MatchString(text) || strings.HasPrefix(strings.ToLower(text), "[background process ") {
			continue
		}
		repo := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value(r.Repository))), ".git")
		if repo == "" {
			continue
		}
		options := map[string]any{}
		for k, project := range active {
			owner := owners[project]
			if owner == "" || (repo != project && repo != owner+"/"+project && repo != project+"-issues") {
				continue
			}
			if workCandidate(r, tasks[k].(map[string]any), map[string]any{"evidence": "adjacent_instruction"}) {
				options[k] = map[string]any{"status": "model_candidate", "evidence": "active_project"}
			}
		}
		if len(options) == 0 {
			continue
		}
		offers[id] = options
		if r.Logical == "" {
			continue
		}
		previous[streamID] = id
		if last == "" || changedSubject(text) {
			continue
		}
		prev := rows[last]
		gap := parseTime(r.UTC).Sub(parseTime(prev.UTC))
		if gap <= 0 || gap > 24*time.Hour || prev.Branch != r.Branch || prev.Repository != r.Repository {
			continue
		}
		excerpts, _ := instructionEvidence(stringsJSON(prev.Chunks), 420)
		prior := scrubGeneral(strings.Join(excerpts, " "))
		if prior != "" && SafeLocalInput(prior) {
			context[id] = continuationEvidence{task: sortedKeys(options)[0], previous: prior}
		}
	}
}
