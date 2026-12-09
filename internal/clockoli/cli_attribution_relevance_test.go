package clockoli

import (
	"testing"

	"github.com/Clockoli/cli/internal/attribution"
)

func TestReconcileTaskRelevantSnippetRejectsGenericSourceText(t *testing.T) {
	tasks := []attribution.Task{
		{Title: "Clockoli cache policy", Description: "Repository cache repair"},
		{Title: "Clockoli report grouping"},
		{Title: "Clockoli invoice picker"},
		{Title: "Clockoli calendar resize"},
		{Title: "Clockoli import validation"},
	}
	for _, tc := range []struct {
		text  string
		exact bool
		want  bool
	}{
		{"Clockoli", false, false},
		{"Unrelated request about Clockoli", false, false},
		{"Improve cache policy", false, true},
		{"Repair calendar resize", false, true},
		{"Fix validation", false, true},
		{"Unrelated context", true, true},
	} {
		if got := reconcileTaskRelevantSnippet(tc.text, tasks, tc.exact); got != tc.want {
			t.Fatalf("task relevance gate: got=%v want=%v", got, tc.want)
		}
	}
}

func TestReconcileProviderActivityExcludesUnrelatedClauses(t *testing.T) {
	tasks := []attribution.Task{{Title: "Clockoli cache policy"}, {Title: "Clockoli report grouping"}}
	for _, tc := range []struct {
		text, want string
		exact      bool
	}{
		{"Improve cache policy. Private unrelated context", "Improve cache policy", false},
		{"Improve cache policy\nPrivate unrelated context", "Improve cache policy", false},
		{"Private unrelated context. Improve cache policy", "Improve cache policy", false},
		{"Private unrelated context", "", false},
		{"Private unrelated context", "Validated direct task URL instruction", true},
	} {
		if got := reconcileTaskRelevantExcerpt(tc.text, tasks, tc.exact); got != tc.want {
			t.Fatalf("task-scoped activity: got=%q want=%q", got, tc.want)
		}
	}
}
