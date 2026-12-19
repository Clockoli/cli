package strategyd

import (
	"encoding/json"
	"fmt"
	"testing"
)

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
