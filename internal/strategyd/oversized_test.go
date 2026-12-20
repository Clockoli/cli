package strategyd

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestOversizedInstructionPreservesIndependentWork(t *testing.T) {
	const start, end = 10, 100
	large := "Investigate the failing build and repair the deployment.\n" + strings.Repeat("diagnostic output: Ω step failed\n", 40000) + "\nRun the tests and report the result."
	events := []Event{
		{Agent: "a", Root: "one", Evidence: "large", At: 20, Text: large},
		{Agent: "a", Root: "one", Evidence: "follow", At: 21, Text: "Confirm the fix."},
		{Agent: "b", Root: "two", Evidence: "independent", At: 22, Text: "Review the release."},
	}
	plan, err := Prepare(events, []Record{{Key: "task", Title: "Release", Start: start, End: end}}, start, end)
	if err != nil || len(plan.Events) != 3 || len(plan.Withheld) != 0 || len(plan.Reduced) != 1 {
		t.Fatalf("prepare: %v; events=%d withheld=%v reduced=%v", err, len(plan.Events), plan.Withheld, plan.Reduced)
	}
	if plan.Events["Q1"].Text != large {
		t.Fatal("original instruction lost")
	}
	var got []string
	for _, packet := range plan.Packets {
		if len(packet.Request()) > packetByteLimit {
			t.Fatal("oversized request")
		}
		for _, session := range packet.Sessions {
			for _, turn := range session.Evaluate {
				got = append(got, turn.ID)
				if !utf8.ValidString(turn.Text) {
					t.Fatal("invalid UTF-8")
				}
				if turn.ID == "Q1" && (!strings.HasPrefix(turn.Text, "Investigate") || !strings.HasSuffix(turn.Text, "report the result.")) {
					t.Fatal("request or ending lost")
				}
			}
		}
	}
	if strings.Join(got, ",") != "Q1,Q2,Q3" {
		t.Fatalf("lost independent instructions: %v", got)
	}
}

func TestUnrepresentableInstructionIsExplicitlyWithheld(t *testing.T) {
	plan := Plan{Reduced: map[string]Reduction{}}
	sessions := []Session{
		{ID: "S1", Titles: []string{strings.Repeat("X", 400)}, Context: []Turn{}, Evaluate: []Turn{{ID: "Q1", Text: strings.Repeat("a", 2000)}}},
		{ID: "S2", Context: []Turn{}, Evaluate: []Turn{{ID: "Q2", Text: "Review the release."}}},
	}
	kept := reduceOversized([]byte(`{}`), sessions, 300, &plan)
	if len(plan.Withheld) != 1 || plan.Withheld[0] != "Q1" || len(kept) != 1 || kept[0].Evaluate[0].ID != "Q2" {
		t.Fatalf("isolation failed: withheld=%v kept=%v", plan.Withheld, kept)
	}
}

func TestWithheldIdentityIsNotDuplicatedWithoutPackets(t *testing.T) {
	p := Plan{
		Events:   map[string]Event{"Q1": {Evidence: "one", Text: "PRIVATE-CONTENT", Unsafe: true}},
		Withheld: []string{"Q1"},
	}
	got, err := p.IsolateUnsafe()
	if err != nil || len(got.Withheld) != 1 {
		t.Fatalf("duplicate withheld identity: %v %v", got.Withheld, err)
	}
}
