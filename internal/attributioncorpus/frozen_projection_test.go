package attributioncorpus

import (
	"strings"
	"testing"
)

func TestFrozenStrategyDCanonicalInstructionProjection(t *testing.T) {
	input := "Inspect the queue.\n\n{\"status\":\"bad\",\"count\":3}\n\nTraceback (most recent call last): ValueError: invalid state"
	got, err := ProjectInstruction(input)
	if err != nil || strings.Contains(got, "\n") || !strings.Contains(got, `{"status":"bad","count":3}`) || !strings.Contains(got, "ValueError: invalid state") {
		t.Fatalf("canonical projection changed: %q, %v", got, err)
	}
	long := strings.Repeat("Inspect queue state and update tests. ", 40) + "Finally repair the parser."
	got, err = ProjectInstruction(long)
	if err != nil || len(got) <= 245 || !strings.Contains(got, "Finally repair the parser.") {
		t.Fatalf("instruction lost its requested action: %d bytes, %v", len(got), err)
	}
}

func TestFrozenStrategyDPhoneProjection(t *testing.T) {
	got, err := ProjectInstruction("Inspect build-203112191234 and the related release")
	if err != nil || !strings.Contains(got, "[phone omitted]") {
		t.Fatalf("frozen corpus redaction changed: %q, %v", got, err)
	}
	got, err = ProjectInstruction("Call +1 415 555 2671 about the release")
	if err != nil || strings.Contains(got, "415 555 2671") || !strings.Contains(got, "[phone omitted]") {
		t.Fatalf("sensitive phone retained: %q, %v", got, err)
	}
}
