package attributioncorpus

import (
	"strings"
	"testing"
)

func TestTechnicalIdentifiersAreNotPhoneNumbers(t *testing.T) {
	for _, identifier := range []string{
		"CVE-2031-109618", "GHSA-ab12-34cd-56ef", "issue #1234567890",
		"v12.34.567890", "2031-12-19", "build-203112191234",
		"ERR-2031-109618", "HTTP/1.1 503", "commit 123456789012",
	} {
		clean, err := RedactSensitiveOnly("Investigate " + identifier)
		if err != nil || !strings.Contains(clean, identifier) {
			t.Fatalf("technical identifier was redacted: %q, %v", identifier, err)
		}
		legacy, _ := Redact("Investigate " + identifier)
		if !strings.Contains(legacy, identifier) {
			t.Fatalf("legacy corpus removed identifier: %q", identifier)
		}
	}
}

func TestStructuredPhoneNumbersRemainRedacted(t *testing.T) {
	for _, number := range []string{"+1 415 555 2671", "(415) 555-2671", "415-555-2671"} {
		clean, err := RedactSensitiveOnly("Call " + number)
		if err != nil || strings.Contains(clean, number) || !strings.Contains(clean, "[phone omitted]") {
			t.Fatalf("structured phone was retained: %q, %v", number, err)
		}
	}
}
