package attributionparity

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFullIndependentEvidenceAndBoundedSections(t *testing.T) {
	text := "Implement delivery reliability. " + strings.Repeat("Keep the original history. ", 105) + "Install the result."
	got, partial := instructionEvidence([]string{text}, instructionBudget)
	if partial || len(got) != 1 || got[0] != text {
		t.Fatal("lost substantive clauses")
	}
	big := "Subject A. " + strings.Repeat("alpha ", 1600) + "Fix dropped requests. " + strings.Repeat("beta ", 1900) + "Report results."
	got, partial = instructionEvidence([]string{big}, instructionBudget)
	sent := strings.Join(got, " ")
	if !partial || utf8.RuneCountInString(sent) > instructionBudget || !strings.Contains(sent, "Fix dropped requests") || !strings.HasPrefix(sent, "Subject A") || !strings.HasSuffix(sent, "Report results.") {
		t.Fatal("unrepresentative large instruction")
	}
	got, _ = instructionEvidence([]string{"Install the adapter. Unrelated personal note PRIVATE.", "Fix logging for /Users/name/PRIVATE at https://example.org/PRIVATE password=PRIVATE", "[fenced code omitted]", "Run tests."}, instructionBudget)
	if s := strings.Join(got, " "); strings.Contains(s, "PRIVATE") || !strings.Contains(s, "Run tests.") {
		t.Fatal("credential or personal data in evidence")
	}
}

func TestExampleFollowUpSwitchAndMultipleObjects(t *testing.T) {
	const target = "https://github.com/team/adapter/pull/64"
	const source = "https://github.com/team/monitor/issues/7"
	prior := activity{Agent: "codex", Logical: "verified", Status: "completed", UTC: "2026-03-01T10:00:00Z", Chunks: `["Implement delivery monitoring for workflow completion and request verification."]`}
	c := conversation{anchor: prior, last: prior, subject: prior, task: "tracking"}
	for _, tc := range []struct {
		prompt       string
		keep, direct bool
	}{
		{"Review " + target, false, true},
		{"Fix the remaining problems in delivery monitoring. Use " + target + " as an example.", true, false},
		{"PR #64 validation demonstrates missing records. Continue delivery monitoring for workflow completion.", true, false},
		{"PR #64 attribution is accepted. Fix the remaining problems.", true, false},
		{"I submitted the following instruction. Review " + target + ". Verify delivery monitoring for workflow completion. Validation ground truth only.", true, false},
		{"Review " + target + ". The example elsewhere needs a test.", false, true},
		{"Switch to PR #64. Implement delivery monitoring for workflow completion.", false, false},
	} {
		row := prior
		row.UTC = "2026-03-01T11:00:00Z"
		raw, _ := json.Marshal([]string{tc.prompt})
		row.Chunks = string(raw)
		if strings.Contains(tc.prompt, target) {
			row.Refs = `["` + target + `"]`
		}
		if c.related(row, source) != tc.keep || strings.HasPrefix(referenceDecision(tc.prompt, target, stringsJSON(row.Refs), true), "direct_") != tc.direct {
			t.Error(tc.prompt)
		}
	}
	if strings.HasPrefix(referenceDecision("Implement both "+source+" and "+target, source, []string{source, target}, true), "direct_") {
		t.Fatal("multiple tasks forced")
	}
}

func TestLocalPrivacyBeforeProvider(t *testing.T) {
	task := map[string]any{"title": "Reconcile durable storage cursors", "canonical_url": "https://github.com/team/delta-issues/issues/4"}
	for _, tc := range []struct {
		repo, text, reason string
		allow              bool
	}{
		{"", "Reconcile durable storage cursors", "ranked_lexical_temporal", false},
		{"", "Fix durable storage cursors in team/delta", "ranked_lexical_temporal", true},
		{"", "Fix durable storage cursors as in the example from team/delta", "ranked_lexical_temporal", false},
		{"", "Reconcile durable storage cursors", "adjacent_instruction", false},
		{"", "Continue", "verified_continuation", true},
		{"personal-project", "Reconcile durable storage cursors", "ranked_lexical_temporal", false},
		{"someone-else/delta", "Reconcile durable storage cursors", "verified_continuation", false},
		{"delta", "Implement my personal app. Reconcile durable storage cursors", "verified_continuation", false},
		{"", "Review tests and code changes", "ranked_lexical_temporal", false},
		{"delta", "Reconcile durable storage cursors", "ranked_lexical_temporal", true},
		{"delta", "Continue", "verified_continuation", true},
	} {
		chunks, _ := json.Marshal([]string{tc.text})
		row := activity{Chunks: string(chunks), Repository: sql.NullString{Valid: tc.repo != "", String: tc.repo}}
		if workCandidate(row, task, map[string]any{"evidence": tc.reason}) != tc.allow {
			t.Error(tc)
		}
	}
}
