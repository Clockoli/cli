package activitysegment

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNativeEvidenceIdentifiersNeverSerialize(t *testing.T) {
	events := Codex([]Event{{SourceID: "private-source", SessionID: "private-session", ID: "private-offset", TurnID: "private-turn", At: time.Unix(100, 0), Kind: "task_started"}})
	messages := Hermes([]HermesMessage{{SourceID: "private-source", ID: "private-row", SessionID: "private-session", ParentSessionID: "private-parent", MessageUID: "private-uid", Role: "user", Provenance: "delegated"}})
	for _, projection := range []any{events, messages} {
		b, err := json.Marshal(projection)
		if err != nil {
			t.Fatal(err)
		}
		for _, native := range []string{"private-source", "private-session", "private-offset", "private-turn", "private-row", "private-parent", "private-uid"} {
			if strings.Contains(string(b), native) {
				t.Fatal("native evidence identifier serialized")
			}
		}
	}
}

func TestNativeBoundariesAndResume(t *testing.T) {
	at := time.Unix(100, 0)
	events := []Event{{SourceID: "file", SessionID: "s", ID: "1", Kind: "task_started", TurnID: "a", At: at}, {SourceID: "file", SessionID: "s", ID: "2", Kind: "message", Role: "user", At: at.Add(time.Second)}, {SourceID: "file", SessionID: "s", ID: "3", Kind: "task_complete", TurnID: "a", At: at.Add(2 * time.Second)}, {SourceID: "file", SessionID: "s", ID: "4", Kind: "message", Role: "user", At: at.Add(3 * time.Second)}}
	got := Codex(events)
	if len(got) != 4 || got[1].TurnID != "a" || got[1].Status != "complete" || got[3].TurnID != "" || got[3].Status != "unresolved" {
		t.Fatalf("association/status mismatch: %+v", got)
	}
	// A cursor restart may supply a previously established active turn, but no
	// end event may be invented by the restart itself.
	resume := Codex(append([]Event{events[0]}, Event{SourceID: "file", SessionID: "s", ID: "5", Kind: "message", Role: "user", At: at.Add(4 * time.Second)}))
	if resume[1].TurnID != "a" || resume[1].Status != "incomplete" {
		t.Fatal("incomplete turn was closed")
	}
	conflict := Codex([]Event{events[0], {SourceID: "file", SessionID: "s", ID: "6", Kind: "task_started", TurnID: "b", At: at.Add(time.Second)}, events[1]})
	if conflict[2].Status != "conflict" || conflict[2].TurnID != "" {
		t.Fatal("ambiguous overlap assigned a turn")
	}
	contradiction := Codex([]Event{events[0], events[1], events[2], {SourceID: "file", SessionID: "s", ID: "7", Kind: "turn_aborted", TurnID: "a", At: at.Add(3 * time.Second)}})
	if contradiction[0].Status != "conflict" || contradiction[1].Status != "conflict" || contradiction[2].Status != "conflict" || contradiction[3].Status != "conflict" {
		t.Fatal("contradictory terminal preserved a false complete turn")
	}
}

func TestHermesProvenanceAndCopiedUID(t *testing.T) {
	rows := []HermesMessage{{SourceID: "db", ID: "1", SessionID: "parent", Role: "user", MessageUID: "u", Provenance: "direct"}, {SourceID: "db", ID: "2", SessionID: "child", ParentSessionID: "parent", Role: "user", MessageUID: "u", Provenance: "direct"}, {SourceID: "db", ID: "3", SessionID: "child", ParentSessionID: "parent", Role: "user", Provenance: "delegated"}, {SourceID: "db", ID: "4", SessionID: "parent", Role: "user", Provenance: "relay"}, {SourceID: "db", ID: "5", SessionID: "parent", Role: "user", Provenance: "compression"}, {SourceID: "db", ID: "6", SessionID: "orphan", Role: "user", Provenance: ""}, {SourceID: "db", ID: "7", SessionID: "parent", Role: "user", Provenance: "direct"}}
	got := Hermes(rows)
	want := []string{"direct", "copy", "delegated", "relay", "compression", "unresolved", "direct"}
	for i := range want {
		if got[i].Classification != want[i] || got[i].SourceID != "db" || got[i].ID != rows[i].ID {
			t.Fatalf("provenance %d: %+v", i, got[i])
		}
	}
}

func TestMissingB2AnchorsAreNotRecovered(t *testing.T) {
	// One anchor is present only in a parented subagent; the other was
	// excluded upstream and therefore cannot be reconstructed from this input.
	got := Hermes([]HermesMessage{{SourceID: "db", ID: "B2-delegated", SessionID: "child", ParentSessionID: "parent", Role: "user", Provenance: "delegated"}})
	if len(got) != 1 || got[0].Classification != "delegated" || got[0].IndependentHuman {
		t.Fatal("subagent promoted to human")
	}
	for _, e := range got {
		if e.ID == "B2-upstream-excluded" {
			t.Fatal("invented upstream anchor")
		}
	}
}
