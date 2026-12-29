package clockoli

import (
	"strings"
	"unicode"

	"github.com/Clockoli/cli/internal/attribution"
)

// reconcileTaskRelevantExcerpt selects only independently relevant clauses.
// This remains a heuristic scope gate, not semantic privacy isolation.
func reconcileTaskRelevantExcerpt(text string, tasks []attribution.Task, exact bool) string {
	if exact {
		// The validated URL reference is sufficient for deterministic linking;
		// never forward unrelated raw context merely to carry that reference.
		return "Validated direct task URL instruction"
	}
	clauses := strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case '\n', '\r', '.', '!', '?', ';':
			return true
		}
		return false
	})
	selected := make([]string, 0, len(clauses))
	for _, clause := range clauses {
		clause = strings.TrimSpace(clause)
		if reconcileTaskRelevantSnippet(clause, tasks, false) {
			selected = append(selected, clause)
		}
	}
	return strings.Join(selected, ". ")
}

// A source-wide lexical index is useful for discovery but a shared product
// word alone is not consent to send an unrelated user request to a provider.
// The gate is label-blind and has no rank window; exact direct references win.
func reconcileTaskRelevantSnippet(text string, tasks []attribution.Task, exact bool) bool {
	if exact {
		return true
	}
	tokenize := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, word := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
			if n := len([]rune(word)); n >= 4 && n <= 80 {
				out[word] = true
			}
		}
		return out
	}
	words := tokenize(text)
	documentFrequency := map[string]int{}
	taskWords := make([]map[string]bool, len(tasks))
	for i, task := range tasks {
		taskWords[i] = tokenize(task.Title + " " + task.Description)
		for word := range taskWords[i] {
			documentFrequency[word]++
		}
	}
	for _, task := range taskWords {
		matched := 0
		distinctiveLong := false
		for word := range task {
			if len(tasks) >= 3 && documentFrequency[word] >= 3 || !words[word] {
				continue
			}
			matched++
			if len([]rune(word)) >= 8 {
				distinctiveLong = true
			}
		}
		if matched >= 2 || distinctiveLong {
			return true
		}
	}
	return false
}
