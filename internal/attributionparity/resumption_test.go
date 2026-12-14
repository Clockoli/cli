package attributionparity

import (
	"strings"
	"testing"
)

func TestResumeVerifiedThreadAcrossBatches(t *testing.T) {
	const task = "work"
	tasks := map[string]any{task: map[string]any{"title": "Catalog telemetry", "canonical_url": "https://github.com/org/delta-issues/issues/6"}}
	makeRow := func(id, stamp, text string) activity {
		return activity{Agent: "codex", Logical: "native", Status: "completed", Alias: id, UTC: stamp, Chunks: text}
	}
	rows := map[string]activity{
		"a": makeRow("a", "2026-03-01T17:40:00Z", `["Implement Delta catalog telemetry with durable request collection and accurate timestamp reporting."]`),
		"b": makeRow("b", "2026-03-03T10:00:00Z", `["<environment_context>"]`),
		"c": makeRow("c", "2026-03-03T10:01:00Z", `["# Files pasted by the user:","## \"# Delta — Current work review\": [private_path omitted]"]`),
		"d": makeRow("d", "2026-03-03T11:20:00Z", `["# Delta — Reporting milestone","Implement durable request collection with accurate timestamp reporting.","Do not edit unrelated files."]`),
		"e": makeRow("e", "2026-03-03T12:20:00Z", `["The next goal is delivery reliability.","Fix the remaining request collection, timestamp and reporting failures."]`),
		"f": makeRow("f", "2026-03-03T13:20:00Z", `["# Omega — Reporting milestone","Implement durable request collection with accurate timestamp reporting."]`),
		"g": makeRow("g", "2026-03-03T14:00:00Z", `["Continue"]`),
	}
	groups := map[string]string{}
	for id := range rows {
		groups[id] = "one"
	}
	for _, prior := range []map[string]string{{"a": task}, {"a": task, "c": task}, {"a": task, "c": task, "d": task}} {
		result := map[string]continuationEvidence{}
		offers := map[string]map[string]any{}
		carryVerified(ContinuationContext{Tasks: prior, Contextual: map[string]bool{"c": true, "d": true}}, groups, rows, offers, tasks, nil, result)
		if len(result) != 3 || result["c"].current != "Delta — Current work review" || !strings.HasPrefix(result["d"].current, "# Delta — Reporting milestone / Implement") || !strings.Contains(result["e"].current, "delivery reliability") {
			t.Fatalf("incorrect continuity: %#v", result)
		}
		for id, c := range result {
			if c.task != task || !strings.HasPrefix(c.previous, "Prior linked task work: Implement Delta") || offers[id][task].(map[string]any)["status"] != "model_candidate" {
				t.Fatal(id, c)
			}
		}
	}
}

func TestNamedResumeBoundaries(t *testing.T) {
	const canonical = "https://example.org/org/delta/issues/7"
	a := activity{Agent: "codex", Status: "completed", Logical: "s", UTC: "2026-03-01T18:00:00Z", Chunks: `["Delta catalog reporting"]`}
	c := conversation{anchor: a, last: a, subject: a, task: "verified"}
	r := a
	r.UTC = "2026-03-03T11:00:00Z"
	for _, s := range []string{"Continue", "Delta — Current work review of issue #8", "Delta — Current work review for a personal project", "Omega — Current work review", "Delta — Resume a football tournament", "Delta — Current work review /Users/someone/folder", "Delta — Current work review [credential omitted]"} {
		r.Chunks = `["` + s + `"]`
		if c.related(r, canonical) {
			t.Fatal(s)
		}
	}
	r.Chunks = `["Delta: Resume catalog reporting"]`
	if !c.related(r, canonical) {
		t.Fatal("lost specific named continuation")
	}
	for _, field := range []string{"logical", "status", "age", "anchor", "branch"} {
		cc, b := c, r
		switch field {
		case "logical":
			b.Logical = "other"
		case "status":
			b.Status = "incomplete"
		case "age":
			b.UTC = "2026-03-03T18:00:01Z"
		case "anchor":
			cc.anchor.Chunks = `["Omega catalog reporting"]`
		case "branch":
			cc.last.Branch.Valid = true
			b.Branch.Valid = true
			b.Branch.String = "other"
		}
		if cc.related(b, canonical) {
			t.Fatal(field)
		}
	}
}

func TestResumedExcerptPrivacy(t *testing.T) {
	r := activity{Chunks: `["# Delta — improve reports","Implement my personal project.","Fix /Users/name/file","Verify https://example.org/private","Resolve delayed timestamps."]`}
	if got := resumedExcerpt(r, ""); got != "# Delta — improve reports / Resolve delayed timestamps." {
		t.Fatal(got)
	}
}
