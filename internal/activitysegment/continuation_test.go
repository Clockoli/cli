package activitysegment

import "testing"

func TestHermesContinuationNewRequestAndCrossLineageUID(t *testing.T) {
	rows := []HermesMessage{
		{SourceID: "db", ID: "1", SessionID: "root", Role: "user", MessageUID: "same", Provenance: "direct"},
		{SourceID: "db", ID: "2", SessionID: "resume", ParentSessionID: "root", Role: "user", MessageUID: "same", Provenance: "continuation_direct"},
		{SourceID: "db", ID: "3", SessionID: "resume", ParentSessionID: "root", Role: "user", MessageUID: "new", Provenance: "continuation_direct"},
		{SourceID: "db", ID: "4", SessionID: "other", Role: "user", MessageUID: "same", Provenance: "direct"},
		{SourceID: "db", ID: "5", SessionID: "resume", ParentSessionID: "root", Role: "user", Provenance: ""},
	}
	got := Hermes(rows)
	want := []string{"direct", "copy", "direct", "direct", "unresolved"}
	for i, w := range want {
		if got[i].Classification != w {
			t.Fatalf("row %d classification %s", i, got[i].Classification)
		}
	}
	if !got[2].IndependentHuman || !got[3].IndependentHuman || got[4].IndependentHuman {
		t.Fatal("continuation provenance changed")
	}
}
