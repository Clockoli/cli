package clockoli

import (
	"strings"
	"time"
	"unicode"

	"github.com/Clockoli/cli/internal/attributioncorpus"
	d "github.com/Clockoli/cli/internal/strategyd"
)

// Task titles in the wire may carry a generated issue and repository suffix.
// Review evidence uses the actual title. A phrase shared by multiple tasks is
// too ambiguous to anchor conversation continuity.
func strategyReviewPhrases(records []d.Record, taskIDs map[string]string, active map[string]bool, asOf int64) map[string]string {
	latest := map[string]d.Record{}
	for _, r := range records {
		id := taskIDs[r.Key]
		if id == "" || !active[r.Key] || r.Known > asOf || r.Start >= asOf {
			continue
		}
		if previous, exists := latest[id]; !exists || r.Known > previous.Known ||
			r.Known == previous.Known && (r.End > previous.End || r.End == previous.End && r.Start > previous.Start) {
			latest[id] = r
		}
	}
	phrases := map[string]string{}
	for id, r := range latest {
		title, _, _ := strings.Cut(r.Title, " · ")
		terms := attributioncorpus.Tokens(title)
		words := strategyReviewWords(title)
		for i := 1; i < len(words); i++ {
			a, b := words[i-1], words[i]
			if a == b || !terms[a] || !terms[b] {
				continue
			}
			phrase := a + " " + b
			if previous, exists := phrases[phrase]; !exists {
				phrases[phrase] = id
			} else if previous != id {
				phrases[phrase] = ""
			}
		}
	}
	return phrases
}

func strategyReviewWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

type strategyReviewAnchor struct {
	task      string
	at        int64
	followups int
}

// A short continuation can be considered against the last unambiguous task
// anchor in the same native conversation, for at most two context windows
// within a four-hour work block. A different or ambiguous direct subject
// replaces the anchor. Inherited candidates never extend the lifetime.
func (a *strategyReviewAnchor) observe(e d.Event, phrases map[string]string, depth int64) map[string]bool {
	if e.Unsafe {
		*a = strategyReviewAnchor{}
		return nil
	}
	if len(phrases) == 0 {
		return nil
	}
	words := strategyReviewWords(e.Text)
	direct := map[string]bool{}
	for i := 1; i < len(words); i++ {
		if id := phrases[words[i-1]+" "+words[i]]; id != "" {
			direct[id] = true
		}
	}
	if len(direct) != 0 {
		*a = strategyReviewAnchor{at: e.At}
		if len(direct) == 1 {
			for id := range direct {
				a.task = id
			}
		}
		return direct
	}
	a.followups++
	if len(words) == 0 || len(words) > 24 || len(e.Text) > 512 {
		*a = strategyReviewAnchor{}
	}
	if a.task != "" && int64(a.followups) <= 2*min(depth, 4) && e.At-a.at <= (4*time.Hour).Milliseconds() {
		return map[string]bool{a.task: true}
	}
	return nil
}
