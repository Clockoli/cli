package strategyd

import (
	"encoding/json"
	"github.com/Clockoli/cli/internal/attributioncorpus"
	"strings"
	"testing"
)

func TestNativeTechnicalInputAndSecretGate(t *testing.T) {
	for _, input := range []string{
		"+ export TIMEOUT_SECONDS=600\nError: context deadline exceeded\nFix the installer",
		"{\"card\":{\"data\":[1,2]}}\nWhy did parsing fail?",
		"```go\nfunc main() { panic(\"failure\") }\n```\nPlease debug",
		"Traceback (most recent call last):\nValueError: invalid data\nContinue the same task",
		"SELECT * FROM events;\nExplain this SQL error",
		"Continue",
	} {
		clean, err := attributioncorpus.RedactSensitiveOnly(input)
		if err != nil || clean != input {
			t.Fatalf("technical evidence changed: %v", err)
		}
		p := Packet{Tasks: json.RawMessage(`{"T1":{"title":"Debugging","intervals":[[1,2]]}}`), Sessions: []Session{{ID: "S1", Context: []Turn{}, Evaluate: []Turn{{"Q1", 1, clean}}}}}
		if !p.SafeForTransmission() {
			t.Fatal("human technical input rejected")
		}
	}
	raw := "Please fix this. password=supersecretvalue"
	clean, err := attributioncorpus.RedactSensitiveOnly(raw)
	if err != nil || strings.Contains(clean, "supersecretvalue") || clean == raw {
		t.Fatal("credential not redacted")
	}
}

func TestTrackerIndependentCatalogAndRename(t *testing.T) {
	for _, key := range []string{"https://github.com/example/project/issues/7", "trello-card-7", "jira:ABC-7", "manual-entry-7"} {
		for _, title := range []string{"Implement queue", "Renamed stream processing"} {
			p, err := Prepare([]Event{{Agent: "codex", Root: "conversation", Session: "conversation", Evidence: "native", Text: "Continue the work", At: 50}}, []Record{{Key: key, Title: title, Start: 1, End: 100, Known: 2}}, 0, 100)
			if err != nil || len(p.Keys) != 1 || p.Keys[0] != key || len(p.Packets) != 1 || !p.Packets[0].SafeForTransmission() {
				t.Fatalf("tracker %q title %q: %v", key, title, err)
			}
		}
	}
}

func TestHostEnvelopeKeepsPastedTechnicalOutput(t *testing.T) {
	for _, x := range []string{"+ export TIMEOUT_SECONDS=600\nPlease fix the test", "{\"card\":1}\nPlease inspect", "Traceback (most recent call last):\nPlease debug"} {
		if HostEnvelope("codex", x) || HostEnvelope("hermes", x) {
			t.Fatal("pasted output mistaken for host message")
		}
	}
	if !HostEnvelope("codex", "<environment_context>injected</environment_context>") || !HostEnvelope("hermes", "[System: Your previous response contained only a notice]") {
		t.Fatal("reserved host envelope retained")
	}
}

func TestUnsafeTurnDoesNotBlockIndependentInstructions(t *testing.T) {
	p, err := Prepare([]Event{
		{Agent: "codex", Root: "one", Session: "one", Evidence: "first", Text: "work", At: 10},
		{Agent: "codex", Root: "one", Session: "one", Evidence: "second", Text: "password=supersecretvalue", At: 20},
		{Agent: "hermes", Root: "two", Session: "two", Evidence: "third", Text: "fix the tests", At: 30},
	}, []Record{{Key: "task", Title: "Tests", Start: 1, End: 100, Known: 2}}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	q, err := p.IsolateUnsafe()
	if err != nil || len(q.Withheld) != 1 || len(q.Packets) != 1 {
		t.Fatalf("isolation failed: %v %+v", err, q.Withheld)
	}
	count := 0
	for _, s := range q.Packets[0].Sessions {
		count += len(s.Evaluate)
	}
	if count != 2 || !q.Packets[0].SafeForTransmission() {
		t.Fatal("safe turns were lost or unsafe text escaped")
	}
}

func TestLocalSanitizationFailureIsolatedByNativeTurn(t *testing.T) {
	p, err := Prepare([]Event{
		{Agent: "codex", Root: "one", Session: "one", Evidence: "first", Text: "continue", At: 10},
		{Agent: "codex", Root: "one", Session: "one", Evidence: "second", Text: "[local sanitization failed]", Unsafe: true, At: 20},
		{Agent: "codex", Root: "two", Session: "two", Evidence: "third", Text: "fix tests", At: 30},
	}, []Record{{Key: "task", Title: "Tests", Start: 1, End: 100, Known: 2}}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	p, err = p.IsolateUnsafe()
	if err != nil || len(p.Withheld) != 1 || p.Events[p.Withheld[0]].Evidence != "second" {
		t.Fatalf("native identity lost: %v", err)
	}
	if len(p.Packets) != 1 || len(p.Packets[0].Sessions) != 2 || !p.Packets[0].SafeForTransmission() {
		t.Fatal("independent turns blocked")
	}
}

func TestUnsafeContextRetainsNativeIdentityWithoutBlockingCurrentTurn(t *testing.T) {
	p, err := Prepare([]Event{
		{Agent: "claude", Root: "one", Session: "one", Evidence: "past-native", Text: "[local sanitization failed]", Unsafe: true, At: 5},
		{Agent: "claude", Root: "one", Session: "one", Evidence: "current-native", Text: "Complete the work", At: 20},
	}, []Record{{Key: "task", Title: "Work", Start: 10, End: 100, Known: 10}}, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	p, err = p.IsolateUnsafe()
	if err != nil || len(p.WithheldContext) != 1 || p.ContextEvents[p.WithheldContext[0]].Evidence != "past-native" {
		t.Fatal("context provenance lost", err)
	}
	if len(p.Packets) != 1 || len(p.Packets[0].Sessions) != 1 || len(p.Packets[0].Sessions[0].Context) != 0 || len(p.Packets[0].Sessions[0].Evaluate) != 1 || !p.Packets[0].SafeForTransmission() {
		t.Fatal("valid current turn blocked")
	}
}

func TestNoTaskCatalogRetainsEligibleNativeRequests(t *testing.T) {
	p, err := Prepare([]Event{
		{Agent: "codex", Root: "one", Session: "one", Evidence: "earlier-native", Text: "Plan the work", At: 5},
		{Agent: "codex", Root: "one", Session: "one", Evidence: "current-native", Text: "Continue", At: 20},
	}, nil, 10, 100)
	if err != nil || len(p.Keys) != 0 || len(p.Packets) != 0 || len(p.Events) != 1 || len(p.ContextEvents) != 1 {
		t.Fatalf("empty catalog discarded native identity: %+v %v", p, err)
	}
	if p.Events["Q1"].Evidence != "current-native" || p.ContextEvents["H1"].Evidence != "earlier-native" {
		t.Fatal("wrong native provenance")
	}
	p, err = p.IsolateUnsafe()
	if err != nil || len(p.Withheld) != 0 {
		t.Fatal("pending request was withheld", err)
	}
}
