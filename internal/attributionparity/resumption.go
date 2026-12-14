package attributionparity

import (
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// A bare "continue" expires overnight. Within the existing 48-hour anchor
// window, a named review of the current work can reopen the same thread.
// This supplies one candidate, never a decision. No attachment is opened.
var namedProject = regexp.MustCompile(`(?i)^#?\s*([a-z][a-z0-9_-]{3,})\s*(?:—|–|:| - )\s*(.+)$`)
var reviewIntent = regexp.MustCompile(`(?i)^(?:current|existing|previous) (?:implementation|work|milestone|project|progress) (?:status|review|progress)\b`)

func (c conversation) resumeHeading(r activity, canonical string) string {
	if c.anchor.Logical != r.Logical || c.anchor.Agent != r.Agent || r.Agent != "codex" || r.Status != "completed" {
		return ""
	}
	s := directText(r)
	title := visibleHeading(s)
	if title == "" && utf8.RuneCountInString(s) <= 180 {
		title = s
	}
	match := namedProject.FindStringSubmatch(title)
	if match == nil || privateAside.MatchString(s) || strings.Contains(title, " omitted]") || scrubGeneral(title) != title {
		return ""
	}
	if !reviewIntent.MatchString(match[2]) && !(resumeClause.MatchString(match[2]) &&
		intersection(allTokens(match[2], 6), allTokens(directText(c.anchor), 6)) >= 2) {
		return ""
	}
	if !projectMatches(match[1], canonical) {
		return ""
	}
	for _, part := range wireClause.Split(scrubGeneral(directText(c.anchor)), -1) {
		if !privateAside.MatchString(part) && words(part)[strings.ToLower(match[1])] {
			return title
		}
	}
	return ""
}

func projectMatches(project, canonical string) bool {
	u, err := url.Parse(canonical)
	if err != nil {
		return false
	}
	path := strings.Split(strings.Trim(u.Path, "/"), "/")
	return len(path) == 4 && (path[2] == "issues" || path[2] == "pull") &&
		(strings.EqualFold(path[1], project) || strings.EqualFold(path[1], project+"-issues"))
}

// For long follow-ups keep the user's stated objective together with a
// bounded piece of implementation evidence. Boilerplate can outscore the
// actual subject when a request includes a long checklist.
var objective = regexp.MustCompile(`(?i)^(?:# |(?:the |our )?(?:(?:immediate|next|main|current) )?(?:priority|goal|objective|milestone) is )`)
var action = regexp.MustCompile(`(?i)^(?:implement|build|fix|investigate|restore|verify|resolve|correct|optimi[sz]e)\b`)

func resumedExcerpt(r activity, fallback string) string {
	const limit = 210
	var heading, instruction string
	for _, chunk := range stringsJSON(r.Chunks) {
		part := strings.TrimSpace(scrubGeneral(chunk))
		if !safeInstruction(part) || privateAside.MatchString(part) || strings.Contains(part, " omitted]") || utf8.RuneCountInString(part) > limit {
			continue
		}
		if heading == "" && objective.MatchString(part) {
			heading = part
		} else if instruction == "" && action.MatchString(part) {
			instruction = part
		}
	}
	if heading == "" {
		return fallback
	}
	for _, tail := range []string{instruction, fallback} {
		if tail != "" && !strings.Contains(heading, tail) && utf8.RuneCountInString(heading+" / "+tail) <= limit {
			return heading + " / " + tail
		}
	}
	return heading
}
