package strategyd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
)

func TestFrozenSessionWireAndTaskSwitch(t *testing.T) {
	records := []Record{
		{Key: "manual-card", Title: "Write guide", Start: 10, End: 90, Known: 1},
		{Key: "jira:LM-2", Title: "Fix queue", Start: 0, End: 100, Known: 1},
	}
	events := []Event{
		{Agent: "codex", Root: "root", Session: "first", Evidence: "context", Text: "Fix the queue", At: 5, Ordinal: 1},
		{Agent: "codex", Root: "root", Session: "first", Evidence: "one", Text: "Continue", At: 20, Ordinal: 2},
		{Agent: "codex", Root: "root", Session: "second", Evidence: "two", Text: "Switch to the guide", At: 21, Ordinal: 3},
		{Agent: "codex", Root: "root", Session: "second", Evidence: "three", Text: "Return to the queue", At: 22, Ordinal: 4},
		{Agent: "codex", Root: "root", Session: "second", Evidence: "four", Text: "Return to the queue", At: 22, Ordinal: 5},
	}
	p, err := Prepare(events, records, 10, 100)
	if err != nil || len(p.Packets) != 1 {
		t.Fatalf("prepare: %v", err)
	}
	want := Prefix() + `{"tasks":{"T1":{"title":"Fix queue","intervals":[[10,100]]},"T2":{"title":"Write guide","intervals":[[10,90]]}},"sessions":[{"id":"S1","titles":[],"contextOnly":[["H1",5,"Fix the queue"]],"evaluate":[["Q1",20,"Continue"],["Q2",21,"Switch to the guide"],["Q3",22,"Return to the queue"],["Q4",22,"Return to the queue"]]}]}`
	if !bytes.Equal(p.Packets[0].Request(), []byte(want)) {
		t.Fatal("frozen wire changed")
	}
	owners, err := p.Packets[0].Validate([]byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[["Q2","Q2","T2"]]}]}`))
	if err != nil || owners["Q1"] != "T1" || owners["Q2"] != "T2" || owners["Q3"] != "T1" || owners["Q4"] != "T1" {
		t.Fatalf("switch/return: %v %v", owners, err)
	}
}

func TestTransmissionSafetyDoesNotReprocessCanonicalPlaceholders(t *testing.T) {
	for _, text := range []string{"Plan password protection", "api_key: [credential_assignment omitted]", "build-203112191234"} {
		if !safeText(text) {
			t.Fatalf("canonical work text rejected: %q", text)
		}
	}
	for _, text := range []string{"password=longSecretExample", "user@example.invalid", "/Users/example/secret", "-----BEGIN PRIVATE KEY-----"} {
		if safeText(text) {
			t.Fatalf("unredacted sensitive value admitted: %q", text)
		}
	}
}

func TestEqualTimestampKeepsNativeOrderAcrossQ10(t *testing.T) {
	records := []Record{{Key: "task", Title: "Work", Start: 1, End: 200, Known: 2}}
	var events []Event
	for i := 1; i <= 12; i++ {
		events = append(events, Event{Agent: "codex", Root: "root", Session: "root", Evidence: fmt.Sprint("native-", i), Text: fmt.Sprint("request ", i), At: 100, Ordinal: int64(i)})
	}
	p, err := Prepare(events, records, 0, 200)
	if err != nil || len(p.Packets) != 1 {
		t.Fatalf("prepare: %v", err)
	}
	for i, turn := range p.Packets[0].Sessions[0].Evaluate {
		if turn.ID != fmt.Sprint("Q", i+1) {
			t.Fatalf("position %d has %s", i, turn.ID)
		}
	}
}

func TestChronologicalCatalogExcludesFutureVersions(t *testing.T) {
	events := []Event{{Agent: "codex", Root: "root", Session: "root", Evidence: "native", Text: "work", At: 50}}
	records := []Record{
		{Key: "old", Title: "Original", Start: 10, End: 70, Known: 20},
		{Key: "old", Title: "Future rename", Description: "Future description", Start: 10, End: 70, Known: 90},
		{Key: "late", Title: "Later task", Start: 45, End: 100, Known: 85},
		{Key: "edited", Title: "Edited later", Start: 15, End: 40, Known: 75},
	}
	p, err := PrepareChronological(events, records, 0, 100, 60)
	if err != nil || len(p.Keys) != 1 || p.Keys[0] != "old" {
		t.Fatalf("visible tasks %v: %v", p.Keys, err)
	}
	var catalog map[string]Task
	if err = json.Unmarshal(p.Packets[0].Tasks, &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog["T1"].Title != "Original" || catalog["T1"].Description != "" || catalog["T1"].Intervals[0][1] != 60 {
		t.Fatal(catalog)
	}
	retro, err := Prepare(events, records, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(retro.Keys) != 3 {
		t.Fatal(retro.Keys)
	}
}
