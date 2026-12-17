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
		// No special continuity for a report about the attribution system.
		{"PR #64 attribution is accepted. Fix the remaining problems.", false, false},
		{"PR #64 review is accepted. Fix the remaining problems.", true, false},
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
	task := map[string]any{"title": "Reconcile durable storage cursors", "canonical_url": "https://github.com/team/delta/issues/4"}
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

func TestVerifiedWorkCanMentionAnotherTarget(t *testing.T) {
	const priorURL = "https://github.com/acme/lagoon/issues/89"
	const otherURL = "https://github.com/acme/harbor/pull/74"
	tasks := map[string]any{
		"alpha": map[string]any{"canonical_url": priorURL, "title": "Restore invoice dates"},
		"beta":  map[string]any{"canonical_url": otherURL, "title": "Import currency rates"},
		"noise": map[string]any{"canonical_url": "https://github.com/acme/harbor/issues/74", "title": "Render icon"},
	}
	makeRow := func(id, stamp, text string) activity {
		chunks, _ := json.Marshal([]string{text})
		a := activity{Alias: id, Agent: "codex", Logical: "L", Repository: sql.NullString{String: "lagoon", Valid: true}, Status: "completed", UTC: "2026-05-17T" + stamp + ":00Z", Chunks: string(chunks)}
		if strings.Contains(text, otherURL) {
			a.Refs = `["` + otherURL + `"]`
		}
		return a
	}
	for _, tt := range []struct {
		text           string
		carry, compete bool
	}{
		{"Invoice timestamps attached to another issue can cause rounding errors. Reconcile invoice timestamps before posting transactions.", true, false},
		{"For Harbor PR #74, the invoice timestamps show rounding errors. Reconcile transactions before posting.", true, true},
		{"Check the invoice timestamps and rounding errors. " + otherURL + " shows the transactions.", true, true},
		{"Review " + otherURL, false, false},
		{"Switch to Harbor PR #74. Check invoice timestamps and rounding errors before posting transactions.", false, false},
		{"Move the invoice timestamps and rounding errors to my private side project.", false, false},
		{"Implement anonymous checkout for a personal store.", false, false},
		{"Share the invoice timestamps and rounding errors with my personal app.", false, false},
		{"Continue", true, false},
	} {
		rows := map[string]activity{
			"a": makeRow("a", "10:00", "Investigate invoice timestamps and rounding errors before posting transactions."),
			"b": makeRow("b", "10:02", tt.text)}
		result := map[string]continuationEvidence{}
		offers := map[string]map[string]any{}
		carryVerified(ContinuationContext{Tasks: map[string]string{"a": "alpha"}}, map[string]string{"a": "team", "b": "team"}, rows, offers, tasks, nil, result)
		admitWork(rows, offers, tasks, result)
		if (offers["b"]["alpha"] != nil) != tt.carry || (offers["b"]["beta"] != nil) != tt.compete || offers["b"]["noise"] != nil {
			t.Errorf("%q: %#v", tt.text, offers["b"])
		}
		if tt.carry && (result["b"].previous == "" || offers["b"]["alpha"].(map[string]any)["status"] != "model_candidate") {
			t.Fatal("missing verified context or automatic assignment")
		}
	}
}

func TestCrossProjectMentionCannotAuthorizePersonalWork(t *testing.T) {
	tasks := map[string]any{"a": map[string]any{"canonical_url": "https://github.com/team/lake/issues/1", "title": "Tune telemetry"}, "b": map[string]any{"canonical_url": "https://github.com/team/wharf/pull/3", "title": "Improve scheduling"}}
	for _, repo := range []string{"side-business", "other/lake", "lake"} {
		row := activity{Repository: sql.NullString{String: repo, Valid: true}, Chunks: `["Move my hobby app to Wharf PR #3 and tune telemetry."]`}
		if repo != "lake" {
			row.Chunks = `["Continue the telemetry work for Wharf PR #3."]`
		}
		offers := map[string]map[string]any{"x": {"a": map[string]any{"status": "model_candidate", "evidence": "verified_continuation"}}}
		admitWork(map[string]activity{"x": row}, offers, tasks, map[string]continuationEvidence{"x": {task: "a"}})
		if len(offers) > 0 {
			t.Fatal("disclosed unrelated activity", repo)
		}
	}
	tasks["fork"] = map[string]any{"canonical_url": "https://github.com/vendor/wharf/pull/3"}
	if got := referencedTasks(activity{Chunks: `["Wharf PR #3"]`}, tasks); len(got) != 0 {
		t.Fatal("ambiguous owner", got)
	}
	if got := referencedTasks(activity{Chunks: `["team/Wharf PR #3"]`}, tasks); len(got) != 1 || !got["b"] {
		t.Fatal("owner omitted", got)
	}
}

func TestCodexSecondaryMessageDoesNotEraseVerifiedSubject(t *testing.T) {
	const subject = "Validate warehouse inventory timestamps before shipment reconciliation."
	const next = "Repair inventory timestamps in warehouse shipment reconciliation and recheck the export."
	const side = "Remove this label from display. LOCAL_SENTINEL"
	tasks := map[string]any{"task": map[string]any{"canonical_url": "https://github.com/org/waterway/issues/9"}}
	row := func(id, turn, stamp, msg string) activity {
		raw, _ := json.Marshal([]string{msg})
		return activity{Alias: id, Agent: "codex", Logical: "thread", Status: "completed",
			Repository: sql.NullString{Valid: true, String: "org/waterway"}, Turn: sql.NullString{Valid: true, String: turn},
			UTC: "2026-06-17T12:" + stamp + ":00Z", Chunks: string(raw)}
	}
	for _, tt := range []struct {
		name, extra, followup string
		want                  bool
	}{
		{"resume subject", side, next, true},
		{"bare continuation", side, "Continue", false},
		{"only ranking noise", side, next, true},
		{"personal transition", "Move this to my private project", next, false},
		{"other work", "Switch to a new project", next, false},
		{"other task", "Review issue #42", next, false},
		{"unrelated", side, "Plan the weekend shopping trip", false},
		{"new project", side, next, false},
		{"new branch", side, next, false},
		{"different turn", side, next, false},
		{"unverified", side, next, false},
		{"running", side, next, false},
		{"missing turn", side, next, false},
		{"contextual", side, next, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := row("a", "one", "00", subject)
			b := row("b", "one", "01", tt.extra)
			c := row("c", "two", "09", tt.followup)
			h := ContinuationContext{Tasks: map[string]string{"a": "task"}}
			switch tt.name {
			case "new project":
				b.Repository.String = "someone/waterway"
			case "new branch":
				a.Branch = sql.NullString{Valid: true, String: "a"}
				b.Branch = sql.NullString{Valid: true, String: "b"}
			case "different turn":
				b.Turn.String = "other"
			case "unverified":
				delete(h.Tasks, "a")
			case "missing turn":
				c.Turn = sql.NullString{}
			case "running":
				c.Status = "incomplete"
			case "contextual":
				h.Contextual = map[string]bool{"a": true}
			}
			rows := map[string]activity{"a": a, "b": b, "c": c}
			result := map[string]continuationEvidence{}
			offers := map[string]map[string]any{}
			if tt.name == "only ranking noise" {
				offers["b"] = map[string]any{"task": map[string]any{"status": "model_candidate", "evidence": "ranked_lexical_temporal"}}
			}
			carryVerified(h, map[string]string{"a": "g", "b": "g", "c": "g"}, rows, offers, tasks, nil, result)
			admitWork(rows, offers, tasks, result)
			if len(offers["b"]) != 0 || (offers["c"]["task"] != nil) != tt.want {
				t.Fatal("unexpected disclosure or lost candidate", offers)
			}
			if tt.want && (offers["c"]["task"].(map[string]any)["status"] != "model_candidate" ||
				!strings.Contains(result["c"].previous, subject) || strings.Contains(result["c"].previous, "LOCAL_SENTINEL")) {
				t.Fatal("wrong continuation context")
			}
		})
	}
}

func TestCodexRecheckBeforePreviousDecisionRematerializes(t *testing.T) {
	const topic = "Check warehouse inventory timestamps and validate shipment reconciliation."
	h := ContinuationContext{Tasks: map[string]string{"a": "task"}}
	tasks := map[string]any{"task": map[string]any{"canonical_url": "https://github.com/org/waterway/issues/9"}}
	rows := map[string]activity{}
	groups := map[string]string{}
	for i, msg := range []string{topic, topic + " Not yet confirmed.", "Remove this label.", topic} {
		id := string(rune('a' + i))
		turn := []string{"one", "two", "two", "three"}[i]
		groups[id] = "team"
		rows[id] = activity{Alias: id, Agent: "codex", Logical: "project", Status: "completed", Turn: sql.NullString{Valid: true, String: turn},
			UTC: "2026-06-17T12:0" + string(rune('0'+i)) + ":00Z", Repository: sql.NullString{Valid: true, String: "org/waterway"}, Chunks: `["` + msg + `"]`}
	}
	offers := map[string]map[string]any{}
	result := map[string]continuationEvidence{}
	carryVerified(h, groups, rows, offers, tasks, nil, result)
	admitWork(rows, offers, tasks, result)
	if result["d"].task != "task" || result["d"].previous != "Prior linked task task: "+topic || len(offers["c"]) != 0 {
		t.Fatal("only the still-verified earlier work may supply context")
	}
}
