package strategyd

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrepareIncrementalNativeIdentityAndBoundedContext(t *testing.T) {
	records := []Record{{Key: "task", Title: "Prepare the release", Start: 1, End: 100, Known: 5}}
	events := []Event{
		{Agent: "agent", Root: "same", Evidence: "a", At: 10, Text: "first"},
		{Agent: "agent", Root: "same", Evidence: "b", At: 20, Text: "continue"},
		{Agent: "agent", Root: "same", Evidence: "c", At: 30, Text: "fix issue"},
		{Agent: "agent", Root: "same", Evidence: "d", At: 40, Text: "switch task"},
		{Agent: "agent", Root: "same", Evidence: "e", At: 50, Text: "return"},
		{Agent: "agent", Root: "other", Evidence: "f", At: 50, Text: "separate"},
		{Agent: "agent", Root: "same", Evidence: "future", At: 90, Text: "future"},
	}
	selected := map[string]bool{"c": true, "d": true, "e": true, "f": true}
	p, err := PrepareIncremental(events, records, selected, 1, 60, 2)
	if err != nil || len(p.Events) != 4 || len(p.Packets) != 1 || len(p.Packets[0].Sessions) != 2 {
		t.Fatalf("plan: %+v, %v", p, err)
	}
	for _, e := range p.Events {
		if !selected[e.Evidence] || e.Evidence == "future" {
			t.Fatalf("wrong evaluated turn: %+v", e)
		}
	}
	first := p.Packets[0].Sessions[0]
	if len(first.Context) != 2 || first.Context[0].Text != "first" || first.Context[1].Text != "continue" || len(first.Evaluate) != 3 || p.Events[first.Evaluate[0].ID].Evidence != "c" {
		t.Fatalf("lost native sequence: %+v", first)
	}
	if bytes.Contains(p.Packets[0].Request(), []byte("future")) {
		t.Fatal("future message leaked")
	}
	// A later pass considers only the new native identity. The same request
	// text is still a distinct case, and the last two turns are context only.
	events = append(events, Event{Agent: "agent", Root: "same", Evidence: "repeat", At: 55, Text: "return"})
	p, err = PrepareIncremental(events, records, map[string]bool{"repeat": true}, 1, 60, 2)
	if err != nil || len(p.Events) != 1 || p.Events["Q1"].Evidence != "repeat" || len(p.Packets[0].Sessions[0].Context) != 2 {
		t.Fatalf("repeat confused with prior case: %+v, %v", p, err)
	}
}

func TestPrepareIncrementalPointInTimeAndAwaitingTask(t *testing.T) {
	e := []Event{{Agent: "agent", Root: "root", Evidence: "one", At: 10, Text: "work"}}
	r := []Record{{Key: "late", Title: "Late task", Start: 9, End: 100, Known: 50}}
	p, err := PrepareIncremental(e, r, map[string]bool{"one": true}, 1, 20, 2)
	if err != nil || len(p.Keys) != 0 || len(p.Events) != 1 || len(p.Packets) != 0 {
		t.Fatalf("future task leaked or lost pending instruction: %+v, %v", p, err)
	}
	p, err = PrepareIncremental(e, r, map[string]bool{"one": true}, 1, 60, 2)
	if err != nil || len(p.Keys) != 1 || len(p.Packets) != 1 || !strings.Contains(string(p.Packets[0].Request()), "Late task") {
		t.Fatalf("late task not visible: %+v, %v", p, err)
	}
	if _, err = PrepareIncremental(e, r, map[string]bool{"missing": true}, 1, 60, 2); err == nil {
		t.Fatal("absent native evidence silently classified")
	}
}
