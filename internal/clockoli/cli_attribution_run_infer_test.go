package clockoli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestRunAttributionSyntheticBatchRequiresExactOffers(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(root, "response.json")
	body, _ := json.Marshal(struct {
		Results []attributionprovider.BatchDecision `json:"results"`
	}{[]attributionprovider.BatchDecision{{ID: "A1", SelectedTaskIDs: []string{"T1", "T2"}, Confidence: "high", ReasonCode: "contextual_work"}}})
	if err := os.WriteFile(fixture, body, 0600); err != nil {
		t.Fatal(err)
	}
	c := attributionRunFlags{provider: "test", testResponse: fixture}
	cases := []attributionprovider.BatchCase{{ID: "A1", TaskOptions: []string{"T1", "T2"}}}
	record, calls, err := runAttributionValidatedBatch(c, "", "synthetic-wire-fingerprint", cases)
	if err != nil || calls != 0 || record.Invocations != 0 || record.Model != "synthetic-test" || len(record.Results) != 1 || len(record.Results[0].SelectedTaskIDs) != 2 {
		t.Fatalf("synthetic test response lost validated multi-task decision: calls=%d err=%v", calls, err)
	}
	if _, _, err := runAttributionValidatedBatch(c, "", "synthetic-wire-fingerprint", []attributionprovider.BatchCase{{ID: "A1", TaskOptions: []string{"T1"}}}); err == nil {
		t.Fatal("unoffered task accepted")
	}
	if _, _, err := runAttributionValidatedBatch(c, "", "synthetic-wire-fingerprint", []attributionprovider.BatchCase{{ID: "A2", TaskOptions: []string{"T1", "T2"}}}); err == nil {
		t.Fatal("response from a different batch case accepted")
	}
}
