package clockoli

import "testing"

func TestAttributionSyncRejectsUnmatchedOpenCodeAndMissingSources(t *testing.T) {
	for _, tc := range []struct {
		name      string
		harnesses []collectionHarness
		want      string
	}{
		{"empty", []collectionHarness{{Harness: "opencode", State: "unavailable"}}, ""},
		{"collected", []collectionHarness{{Harness: "opencode", State: "complete", Sources: 1, Observations: 1}}, ""},
		{"missing", []collectionHarness{{Harness: "codex", State: "complete", Sources: 2, Missing: 1}}, "collection_incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := attributionSyncMatchingGap(collectionReport{State: "complete", Harnesses: tc.harnesses}); got != tc.want {
				t.Fatalf("matching gap %q, want %q", got, tc.want)
			}
		})
	}
}
