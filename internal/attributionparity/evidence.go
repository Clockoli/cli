package attributionparity

import (
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/attributionprivacy"
)

const instructionBudget = 6144

var (
	personalWork    = regexp.MustCompile(`(?i)\b(?:(?:personal (?:side )?|my (?:own )?(?:side|private|hobby) |private (?:side )?)(?:project|account|repo(?:sitory)?|store|app)|in my free time)\b|личн(?:ый|ого|ом) проект`)
	sensitiveClause = regexp.MustCompile(`(?i)\b(?:personal (?:note|account|project|repo|work)|unrelated personal|private (?:aside|note)|in parallel (?:with|since)|in my free time|authorization\s*:|context:\s*selection|pasted text contains the user)\b|(?:BEGIN [A-Z ]*PRIVATE KEY)`)
	opaqueValue     = regexp.MustCompile(`[^\s]{300,}`)
	supporting      = regexp.MustCompile(`(?i)\b(?:examples?|for instance|such as|illustration|reference only|as (?:a )?reference|supporting material|validation (?:target|case|only)|(?:validation|review|result) (?:is |was |has been )?(?:accepted|verified|completed|confirmed)|(?:already|previously) validated|(?:do not|don't|never) (?:use|work on|change|modify)|test (?:fixture|case|input)|ground truth only)\b|например|для примера|образец`)
	quotation       = regexp.MustCompile(`(?i)\b(?:submitted|sent|gave) (?:the following|this) (?:genuine |actual )?(?:prompt|instruction|request)|\b(?:quoted request|sample input)\b`)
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
	// A missing or redacted working directory is not positive work
	// evidence. Even several exact title words can occur in personal work.
	// An authenticated prior link can establish scope without a project name.
	if repo == "" {
		if verified {
			return true
		}
		if offer["evidence"] == "reference_mention" {
			return strings.HasPrefix(referenceDecision(text, raw, []string{raw}, true), "direct_")
		}
		if len(path) < 3 || path[0] == "" || path[1] == "" {
			return false
		}
		// An explicit owner/repository in a work directive is project context.
		// A URL, bare project token or a quoted example does not qualify.
		project := path[0] + "/" + path[1]
		// Keep the existing exact directive check local. Outbound redaction
		// cannot be used to parse a qualified name once all slugs are hidden.
		local := wireEmail.ReplaceAllString(wireLink.ReplaceAllString(localPath.ReplaceAllString(recognizableSecret.ReplaceAllString(attributionprivacy.RedactPassword(text), " "), " "), " "), " ")
		for _, s := range wireClause.Split(strings.ToLower(local), -1) {
			if !refClause.MatchString(s) || supporting.MatchString(s) || quotation.MatchString(text) {
				continue
			}
			for _, word := range strings.Fields(s) {
				if strings.Trim(word, ".,:;()") == project {
					return true
				}
			}
		}
		return false
	}
	if len(path) < 3 {
		return false
	}
	full := path[1]

	if strings.Contains(repo, "/") {
		owner, name, _ := strings.Cut(repo, "/")
		if owner != path[0] {
			return false
		}
		repo = name
	}
	if repo != full {
		return false
	}
	if verified || offer["evidence"] == "adjacent_instruction" || offer["evidence"] == "reference_mention" && !supportingRef(text, raw) {
		return true
	}
	if offer["evidence"] == "reference_mention" {
		return false
	}
	title, _ := task["title"].(string)
	normalized := words(scrubGeneral(title))
	for _, term := range []string{"omitted", "link", "credential", "update", "changes", "issue", "request", "implementation", "tests", "test", "code", "github", "review"} {
		delete(normalized, term)
	}
	hit := intersection(normalized, words(scrubGeneral(text)))
	return hit >= 1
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

// Admission applies to the instruction. Once its current, verified work
// context qualifies, a competing catalog reference is a choice, not a
// second disclosure. A mention can never authorize transmission by itself.
func admitWork(rows map[string]activity, offers map[string]map[string]any, tasks map[string]any, continuations map[string]continuationEvidence) int {
	removed := 0
	for id, choices := range offers {
		row := rows[id]
		contextTask := continuations[id].task
		verified := false
		for task, v := range choices {
			offer := v.(map[string]any)
			if !workCandidate(row, tasks[task].(map[string]any), offer) {
				delete(choices, task)
				removed++
			} else if task == contextTask && offer["evidence"] == "verified_continuation" {
				verified = true
			}
		}
		if len(choices) == 0 {
			delete(offers, id)
			continue
		}
		if !verified {
			continue
		}
		for task := range referencedTasks(row, tasks) {
			if task == contextTask {
				continue
			}
			// A directive near a URL can describe the previous task. Let the
			// provider see both choices, including the actual prior instruction.
			choices[task] = map[string]any{"status": "model_candidate", "evidence": "reference_mention"}
		}
	}
	return removed
}

var qualifiedNumber = regexp.MustCompile(`(?i)\b([a-z0-9_.-]+(?:/[a-z0-9_.-]+)?)\s+(pr|issue)\s*#([0-9]+)\b`)

// Use canonical links or an unambiguous repository, kind and number in
// the authorized catalog. Never expand a bare number across repositories.
func referencedTasks(row activity, tasks map[string]any) map[string]bool {
	refs := stringSet(stringsJSON(row.Refs))
	mentions := qualifiedNumber.FindAllStringSubmatch(strings.ToLower(directText(row)), -1)
	found := map[string]bool{}
	if len(refs) == 0 && len(mentions) == 0 {
		return found
	}
	unique := map[string]string{}
	for id, raw := range tasks {
		link := raw.(map[string]any)["canonical_url"].(string)
		if refs[link] {
			found[id] = true
		}
		u, err := url.Parse(strings.ToLower(link))
		if err != nil || u.Hostname() != "github.com" {
			continue
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 4 {
			continue
		}
		for _, m := range mentions {
			if m[3] != parts[3] || m[1] != parts[1] && m[1] != parts[0]+"/"+parts[1] || !(m[2] == "pr" && parts[2] == "pull" || m[2] == "issue" && parts[2] == "issues") {
				continue
			}
			if seen, ok := unique[m[0]]; ok && seen != id {
				unique[m[0]] = ""
			} else {
				unique[m[0]] = id
			}
		}
	}
	for _, id := range unique {
		if id != "" {
			found[id] = true
		}
	}
	return found
}

// SafeLocalInput reuses the preflight policy before a generic request can
// become conversation context. Full candidate-dependent admission still runs.
func SafeLocalInput(text string) bool {
	return !personalWork.MatchString(text) && !generatedContext.MatchString(text) && !generalMachine.MatchString(text) && !sensitiveClause.MatchString(text) && !attributionprivacy.HasPassword(text)
}
