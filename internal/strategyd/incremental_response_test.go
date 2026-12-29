package strategyd

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestIncrementalValidationIsolatesErrorsInLargePacket(t *testing.T) {
	packet := Packet{Tasks: json.RawMessage(`{"T1":{},"T2":{}}`)}
	for i := 0; i < 6; i++ {
		session := Session{ID: fmt.Sprint("S", i+1)}
		for j := 0; j < 60; j++ {
			session.Evaluate = append(session.Evaluate, Turn{ID: fmt.Sprint("Q", i*60+j+1)})
		}
		packet.Sessions = append(packet.Sessions, session)
	}
	response := `{"sessions":[
		{"id":"S1","primary":"T1","exceptions":[{"first":"Q9","last":"Q9","owner":"unrelated"},{"first":"Q10","last":"Q10","owner":["T1","unrelated"]}]},
		{"id":"S2","primary":"T2","exceptions":[{"first":"Q62","last":"Q63","owner":["T2","T1"]}]},
		{"id":"S3","primary":"T1","exceptions":[{"first":"Q122","last":"Q125","owner":["T2"]},{"first":"Q124","last":"Q126","owner":"unresolved"}]},
		{"id":"S4","primary":"T1","exceptions":[{"first":"Q121","last":"Q183","owner":["T2"]}]},
		{"id":"S5","primary":null,"exceptions":[{"first":"Q243","last":"Q244","owner":["T1"]},{"first":"Q245","last":"Q245","owner":["T99"]},{"first":"Q246","last":"Q246","owner":["T2","T2"]}]},
		{"id":"S6","primary":"T1","exceptions":[{"first":"Q302","last":"Q302","owner":["T1"],"unexpected":true}]}
	]}`
	owners, err := packet.ValidateIncremental([]byte(response), true)
	if err != nil || len(owners) != 360 {
		t.Fatalf("validate: %d cases, %v", len(owners), err)
	}
	want := map[string]string{
		"Q8": "T1", "Q9": "unrelated", "Q10": TechnicalFailure, "Q11": "T1",
		"Q61": "T2", "Q62": "T2+T1", "Q63": "T2+T1", "Q64": "T2",
		"Q121": "T1", "Q122": TechnicalFailure, "Q124": TechnicalFailure, "Q126": TechnicalFailure, "Q127": "T1",
		"Q181": TechnicalFailure, "Q240": TechnicalFailure,
		"Q241": TechnicalFailure, "Q243": "T1", "Q244": "T1", "Q245": TechnicalFailure, "Q246": TechnicalFailure, "Q300": TechnicalFailure,
		"Q301": "T1", "Q302": TechnicalFailure, "Q303": "T1",
	}
	for q, owner := range want {
		if owners[q] != owner {
			t.Errorf("%s = %q, want %q", q, owners[q], owner)
		}
	}
	for _, tc := range []struct{ old, replacement string }{
		{`"id":"S6"`, `"id":"unknown"`},
		{`"id":"S6"`, `"id":"S6","id":"S6"`},
		{`"sessions":`, `"other":0,"sessions":`},
		{`"exceptions":[`, `"exceptions":!`},
	} {
		bad := strings.Replace(response, tc.old, tc.replacement, 1)
		if _, err := packet.ValidateIncremental([]byte(bad), true); err == nil {
			t.Errorf("ambiguous packet root accepted when replacing %q", tc.old)
		}
	}
	duplicate := strings.Replace(response, `"id":"S6"`, `"id":"S5"`, 1)
	got, err := packet.ValidateIncremental([]byte(duplicate), true)
	if err != nil || got["Q243"] != TechnicalFailure || got["Q301"] != TechnicalFailure || got["Q62"] != "T2+T1" {
		t.Fatalf("identifiable duplicate and missing session: %+v %v", got, err)
	}
}

func TestIncrementalLegacyReplayDoesNotInheritInvalidRange(t *testing.T) {
	packet := Packet{Tasks: json.RawMessage(`{"T1":{},"T2":{}}`), Sessions: []Session{{ID: "S1", Evaluate: []Turn{{ID: "Q1"}, {ID: "Q2"}, {ID: "Q3"}, {ID: "Q4"}}}}}
	response := []byte(`{"sessions":[{"id":"S1","primary":"T1","exceptions":[["Q2","Q2","unrelated"],["Q3","Q3","T1+unrelated"],["Q4","Q4","T1+T2"]]}]}`)
	owners, err := packet.ValidateIncremental(response, false)
	if err != nil || owners["Q1"] != "T1" || owners["Q2"] != "unrelated" || owners["Q3"] != TechnicalFailure || owners["Q4"] != "T1+T2" {
		t.Fatalf("unexpected legacy replay: %+v %v", owners, err)
	}
	if _, err := packet.Validate(response); err == nil {
		t.Fatal("frozen retrospective validator accepted a mixed owner")
	}
	if !json.Valid([]byte(IncrementalResponseSchema)) || !strings.Contains(IncrementalPrefix(), "nonempty array") ||
		strings.Contains(IncrementalPrefix(), "joined with +") || !strings.Contains(Prefix(), "joined with +") {
		t.Fatal("incremental and frozen wire contracts were not kept separate")
	}
}
