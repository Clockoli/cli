package attributionparity

import (
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

const instructionBudget = 6144

var (
	personalWork    = regexp.MustCompile(`(?i)\b(?:my (?:own )?personal (?:side )?(?:project|account|repo|store|app)|in my free time|private (?:side )?project|personal (?:side )?project|personal repository)\b|личн(?:ый|ого|ом) проект`)
	sensitiveClause = regexp.MustCompile(`(?i)\b(?:personal (?:note|account|project|repo|work)|unrelated personal|private (?:aside|note)|in parallel (?:with|since)|in my free time|authorization\s*:|context:\s*selection|pasted text contains the user)\b|(?:BEGIN [A-Z ]*PRIVATE KEY)`)
	opaqueValue     = regexp.MustCompile(`[^\s]{300,}`)
	supporting      = regexp.MustCompile(`(?i)\b(?:examples?|for instance|such as|illustration|reference only|as (?:a )?reference|supporting material|validation (?:target|case|demonstrates?|only|ground truth)|(?:validation|attribution|review|result) (?:is |was |has been )?(?:accepted|verified|completed|confirmed)|(?:already|previously) validated|(?:do not|don't|never) (?:hardcode|tune|optimi[sz]e|use|work on|change|modify)|test (?:fixture|case|input)|ground truth only)\b|например|для примера|образец`)
	quotation       = regexp.MustCompile(`(?i)\b(?:submitted|sent|gave) (?:the following|this) (?:genuine |actual )?(?:prompt|instruction|request)|\b(?:validation ground truth only|quoted request|sample input)\b`)
	realSwitch      = regexp.MustCompile(`(?i)\b(?:switch(?:ing)? to|instead work on|start work on|new task|change projects?)\b|переключ`)
)

// Interpret a reference in its own sentence. An example elsewhere in a
// checklist cannot neutralize a separate instruction to work on another PR.
func supportingRef(text, ref string) bool {
	found := false
	for _, part := range wireClause.Split(text, -1) {
		if !strings.Contains(part, ref) {
			continue
		}
		found = true
		part = wireLink.ReplaceAllString(part, "")
		if realSwitch.MatchString(part) || !(supporting.MatchString(part) || quotation.MatchString(text)) {
			return false
		}
	}
	return found
}

func changedSubject(text string) bool {
	if !changeSubject.MatchString(text) {
		return false
	}
	for _, part := range wireClause.Split(text, -1) {
		if changeSubject.MatchString(part) && (realSwitch.MatchString(part) || !supporting.MatchString(part)) {
			return true
		}
	}
	return false
}

// Admission is local and precedes both the shortlist cap and export of
// evidence. Ranking signals such as a branch number or proximity alone
// cannot authorize transmission from another native project.
func workCandidate(r activity, task map[string]any, offer map[string]any) bool {
	text := directText(r)
	if personalWork.MatchString(text) || generatedContext.MatchString(text) || generalMachine.MatchString(text) {
		return false
	}
	if offer["status"] == "deterministic" {
		return true
	}
	raw, _ := task["canonical_url"].(string)
	repo := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value(r.Repository))), ".git")
	u, err := url.Parse(strings.ToLower(raw))
	if err != nil {
		return false
	}
	path := strings.Split(strings.Trim(u.Path, "/"), "/")
	verified := offer["evidence"] == "verified_continuation"
	if repo != "" {
		if len(path) < 3 {
			return false
		}
		full := path[1]
		base := strings.TrimSuffix(full, "-issues")
		if strings.Contains(repo, "/") {
			owner, name, _ := strings.Cut(repo, "/")
			if owner != path[0] {
				return false
			}
			repo = name
		}
		if repo != full && repo != base && repo != "manticore-"+base && !(verified && len(base) >= 4 && strings.HasSuffix(repo, "-"+base)) {
			return false
		}
		if verified || offer["evidence"] == "adjacent_instruction" || offer["evidence"] == "reference_mention" && !supportingRef(text, raw) {
			return true
		}
	}
	if verified || offer["evidence"] == "adjacent_instruction" {
		return true
	}
	if offer["evidence"] == "reference_mention" {
		return strings.Contains(text, raw) && !supportingRef(text, raw)
	}
	title, _ := task["title"].(string)
	normalized := words(scrubGeneral(title))
	for _, term := range []string{"omitted", "link", "credential", "update", "changes", "issue", "request", "implementation", "tests", "test", "code", "github", "review"} {
		delete(normalized, term)
	}
	hit := intersection(normalized, words(scrubGeneral(text)))
	return hit >= 3 || repo != "" && hit >= 1
}

// Project only user evidence, before considering any task titles. Keep
// complete short requests. Long ones retain ordered section boundaries,
// action items and samples across the body, including the conclusion.
func instructionEvidence(chunks []string, budget int) ([]string, bool) {
	raw := strings.Join(chunks, " ")
	if budget < 16 {
		return nil, true
	}
	if personalWork.MatchString(raw) {
		return nil, true
	}
	if strings.HasPrefix(raw, "# Files pasted by the user:") {
		if heading := visibleHeading(raw); heading != "" {
			return []string{truncateRunes(heading, budget)}, true
		}
		return nil, true
	}
	if !safeInstruction(raw) {
		return nil, true
	}
	var parts []string
	partial := false
	for _, chunk := range chunks {
		clean := scrubGeneral(chunk)
		if generatedContext.MatchString(clean) || generalMachine.MatchString(clean) || opaqueValue.MatchString(clean) {
			partial = true
			continue
		}
		pos := 0
		add := func(end int) {
			s := strings.TrimSpace(clean[pos:end])
			pos = end
			if s == "" {
				return
			}
			if sensitiveClause.MatchString(s) || privateAside.MatchString(s) || generalMachine.MatchString(s) || strings.HasPrefix(s, "[credential omitted]") || strings.HasPrefix(s, "[fenced code omitted]") || strings.HasPrefix(s, "[source line omitted]") || strings.HasPrefix(s, "[command omitted]") {
				partial = true
				return
			}
			parts = append(parts, s)
		}
		for _, loc := range wireClause.FindAllStringIndex(clean, -1) {
			add(loc[1])
		}
		add(len(clean))
	}
	if len(parts) == 0 {
		return nil, true
	}
	joined := strings.Join(parts, " ")
	if utf8.RuneCountInString(joined) <= budget {
		return []string{joined}, partial
	}
	// Reserve the first and last section. Within each intervening region
	// favor a heading or an imperative over narrative boilerplate.
	runes := []rune(joined)
	n := min(10, max(2, budget/240))
	width := budget/n - 2
	var out []string
	for i := 0; i < n; i++ {
		start, end := len(runes)*i/n, len(runes)*(i+1)/n
		body := runes[start:end]
		off := 0
		if i == n-1 {
			off = len(body) - width
		} else if i != 0 {
			if at := section.FindStringIndex(string(body)); at != nil {
				off = min(len(body)-width, utf8.RuneCountInString(string(body)[:at[0]]))
			}
		}
		out = append(out, strings.TrimSpace(string(body[off:off+width])))
	}
	return out, true
}

var section = regexp.MustCompile(`(?i)#{1,4} |\b(?:implement|investigate|verify|fix|support|preserve|correct|recover|avoid|report|ensure|optimi[sz]e|test|install|do not)\b`)
