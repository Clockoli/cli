package attributionparity

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type continuationEvidence struct{ task, current, previous string }

var resumeOnly = regexp.MustCompile(`(?i)^(?:continue|proceed|keep going|продолжай|продолжи|продолжаем)[.!]?$`)
var subjectName = regexp.MustCompile(`\b[A-Z][A-Za-z0-9_-]{4,}\b`)
var resumeClause = regexp.MustCompile(`(?i)\b(?:continue|resume|proceed|existing|same|previous)\b|продолж|предыдущ`)

// Scattered generic words can also overlap unrelated catalog titles.
func containsTitlePhrase(title, text string) bool {
	tokens := tokenize(title)
	joined := " " + strings.Join(tokenize(text), " ") + " "
	for j := 2; j < len(tokens); j++ {
		if strings.Contains(joined, " "+strings.Join(tokens[j-2:j+1], " ")+" ") {
			return true
		}
	}
	return false
}

// One preceding direct instruction must independently qualify. Carry only a
// bounded, redacted title-bearing clause, never an assignment or whole prompt.
func verifiedContinuation(prev, now activity, title string) (continuationEvidence, bool) {
	var no continuationEvidence
	gap := parseTime(now.UTC).Sub(parseTime(prev.UTC))
	if now.Logical == "" || prev.Logical != now.Logical || prev.Agent != now.Agent || gap <= 0 || gap > 24*time.Hour ||
		(now.Agent != "codex" && now.Agent != "hermes") ||
		now.Agent == "codex" && (prev.Status != "completed" || now.Status != "completed" || now.Turn.Valid && now.Turn == prev.Turn) ||
		prev.Repository.Valid && now.Repository.Valid && prev.Repository.String != now.Repository.String {
		return no, false
	}
	before, current := stringsJSON(prev.Chunks), stringsJSON(now.Chunks)
	a, b := strings.Join(before, " "), strings.TrimSpace(strings.Join(current, " "))
	if b == "" || changeSubject.MatchString(b) || generatedContext.MatchString(b) || generalMachine.MatchString(b) || strings.HasPrefix(b, "<") || strings.HasPrefix(b, "[") {
		return no, false
	}
	terms := words(wireLink.ReplaceAllString(title, ""))
	prior, _ := salientGeneral(before, terms, 210)
	if len(prior) == 0 || intersection(words(prior[0]), terms) < 3 || !containsTitlePhrase(title, prior[0]) {
		return no, false
	}
	sanitized, _ := instructionEvidence(before, 600)
	if len(sanitized) == 0 {
		return no, false
	}
	c := continuationEvidence{previous: strings.Join(sanitized, " … ")}
	if resumeOnly.MatchString(b) {
		c.current = b
		return c, true
	}
	// A substantive continuation must share a named subject and several
	// terms with the original request. Prefer the clause naming that subject.
	shared := allTokens(a, 6)
	if intersection(shared, allTokens(b, 6)) < 3 {
		return no, false
	}
	for _, chunk := range current {
		if generatedContext.MatchString(chunk) || generalMachine.MatchString(chunk) {
			continue
		}
		for _, part := range wireClause.Split(scrubGeneral(chunk), -1) {
			part = strings.TrimSpace(part)
			if !resumeClause.MatchString(part) || intersection(shared, allTokens(part, 6)) < 2 || utf8.RuneCountInString(part) > 210 {
				continue
			}
			for _, pos := range subjectName.FindAllStringIndex(part, -1) {
				if pos[0] == 0 {
					continue
				}
				name := part[pos[0]:pos[1]]
				if strings.Contains(a, " "+name) && words(a)[strings.ToLower(name)] {
					c.current = part
					return c, true
				}
			}
		}
	}
	return no, false
}

// Collect candidates before modifying offers so evidence cannot propagate
// transitively or depend on map iteration order. Retain the four-choice cap.
func continuationOffers(rows map[string]activity, offers map[string]map[string]any, tasks map[string]any, ranks map[string]map[string]map[string]any) map[string]continuationEvidence {
	result := map[string]continuationEvidence{}
	for id, r := range rows {
		prior := stringsJSON(r.Prior)
		if len(prior) == 0 {
			continue
		}
		prev := prior[len(prior)-1]
		if rows[prev].UTC == "" {
			continue
		}
		for task, raw := range offers[prev] {
			if raw.(map[string]any)["status"] != "model_candidate" || offers[id][task] != nil || ranks[task][id] == nil {
				continue
			}
			c, ok := verifiedContinuation(rows[prev], r, tasks[task].(map[string]any)["title"].(string))
			if !ok {
				continue
			}
			if _, ambiguous := result[id]; ambiguous {
				delete(result, id)
				break
			}
			c.task = task
			result[id] = c
		}
	}
	for id, c := range result {
		if offers[id] == nil {
			offers[id] = map[string]any{}
		}
		prev := stringsJSON(rows[id].Prior)
		anchor := ranks[c.task][prev[len(prev)-1]]
		offers[id][c.task] = map[string]any{"status": "model_candidate", "rank": ranks[c.task][id]["rank"], "score": anchor["score"], "evidence": "adjacent_instruction"}
	}
	return result
}
