package attributionparity

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var pointsBack = regexp.MustCompile(`(?i)\b(it|that|those|them|there|again|also|too|this|these)\b|^(?:повтори|продолж|исправь|проверь|запусти)`)
var checksOnly = regexp.MustCompile(`(?i)^(?:run|retry|rerun) (?:the )?tests?[.!]?$`)

// Only supply context to a model. A lexical anchor does not prove task
// ownership. Never chain these offers or cross a filtered or ambiguous turn.
func genericAdjacent(previous map[string]string, rows map[string]activity, offers map[string]map[string]any, tasks map[string]any, ranks map[string]map[string]map[string]any, contexts map[string]continuationEvidence) {
	add := map[string]continuationEvidence{}
	for id, prev := range previous {
		r, p := rows[id], rows[prev]
		if (r.Agent != "kimi" && r.Agent != "kilocode") || p.Agent != r.Agent || p.Logical == "" || p.Logical != r.Logical || !r.Repository.Valid || p.Repository != r.Repository || p.UTC == "" || r.UTC == "" {
			continue
		}
		prior := stringsJSON(r.Prior)
		if len(prior) == 0 || prior[len(prior)-1] != prev {
			continue
		}
		gap := parseTime(r.UTC).Sub(parseTime(p.UTC))
		text := directText(r)
		if gap <= 0 || gap > time.Hour || !SafeLocalInput(text) || !SafeLocalInput(directText(p)) || !safeInstruction(text) || changedSubject(text) || realSwitch.MatchString(text) || len(stringsJSON(r.Refs)) != 0 || issueNumber.MatchString(text) || strings.Contains(text, "/") || utf8.RuneCountInString(text) > 140 {
			continue
		}
		if !resumeClause.MatchString(text) && !pointsBack.MatchString(text) && !checksOnly.MatchString(text) {
			continue
		}
		// A different well-supported subject wins over ellipsis.
		blocked := false
		for k, v := range offers[id] {
			if v.(map[string]any)["status"] == "deterministic" || ranks[k][id]["term_overlap"].(int) >= 2 {
				blocked = true
			}
		}
		if blocked {
			continue
		}
		task := ""
		for k, v := range offers[prev] {
			anchor := ranks[k][prev]
			if anchor == nil || ranks[k][id] == nil || !anchor["repository_hint"].(bool) || !ranks[k][id]["repository_hint"].(bool) {
				continue
			}
			if v.(map[string]any)["status"] != "deterministic" && anchor["term_overlap"].(int) < 3 {
				continue
			}
			if task != "" {
				task = ""
				break
			}
			task = k
		}
		if task == "" || offers[id][task] != nil || !workCandidate(r, tasks[task].(map[string]any), map[string]any{"evidence": "adjacent_instruction"}) {
			continue
		}
		priorText, _ := instructionEvidence(stringsJSON(p.Chunks), 320)
		if len(priorText) > 0 {
			add[id] = continuationEvidence{task: task, current: text, previous: strings.Join(priorText, " … ")}
		}
	}
	for id, c := range add {
		if offers[id] == nil {
			offers[id] = map[string]any{}
		}
		offers[id][c.task] = map[string]any{"status": "model_candidate", "rank": ranks[c.task][id]["rank"], "score": ranks[c.task][previous[id]]["score"], "evidence": "adjacent_instruction"}
		contexts[id] = c
	}
}
