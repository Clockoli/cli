package clockoli

import (
	"testing"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

func TestPriorContextDoesNotTreatUnlinkedPreviousTextAsDecision(t *testing.T) {
	wire := []byte(attributionprovider.BatchPreamble + `{"cases":[{"case_id":"a","activity":{"preceding_user_context":[{"redacted_context":["Prior linked task abc: Previous request"]}]}},{"case_id":"b","activity":{"preceding_user_context":[{"redacted_context":["Previous request"]}]}}]}`)
	got := priorContextTasks(wire)
	if len(got) != 1 || got["a"] != "abc" || priorContextTasks(wire[1:]) != nil {
		t.Fatal("lost contextual provenance")
	}
}
