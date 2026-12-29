package attributioncorpus

import (
	"regexp"
	"strings"
)

var actionURL = regexp.MustCompile(`^https://github\.com/[a-zA-Z0-9][a-zA-Z0-9-]{0,38}/[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}/actions/runs/[1-9][0-9]{0,18}(/job/[1-9][0-9]{0,18})?/?$`)

// Accept a single user-submitted run link, never an arbitrary tool log,
// quoted example, embedded credential or differently labelled destination.
func actionLink(text string) string {
	if len(text) > 1024 {
		return ""
	}
	link := strings.TrimSpace(text)
	if strings.HasPrefix(link, "[") && strings.HasSuffix(link, ")") {
		a, b, ok := strings.Cut(link[1:len(link)-1], "](")
		if !ok || a != b {
			return ""
		}
		link = a
	}
	if !actionURL.MatchString(link) {
		return ""
	}
	return link
}
