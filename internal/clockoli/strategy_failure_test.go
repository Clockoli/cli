package clockoli

import (
	"context"
	"errors"
	"testing"

	ap "github.com/Clockoli/cli/internal/attributionprovider"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type failedStructuredRunner struct{ err error }

func (f failedStructuredRunner) RunStructured(context.Context, ap.BatchRequest, []byte) (ap.StructuredResult, error) {
	return ap.StructuredResult{Events: []byte(`{"type":"thread.started"}`)}, f.err
}

func TestSemanticPacketFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ap.ErrUnavailable, "preflight_failed"},
		{ap.ErrInvalidRequest, "preflight_failed"},
		{ap.ErrInvalidOutput, "response_invalid"},
		{ap.ErrFailed, "execution_uncertain"},
		{context.DeadlineExceeded, "execution_uncertain"},
		{context.Canceled, "execution_uncertain"},
	} {
		if got := failedPacketStatus(tc.err); got != tc.want {
			t.Fatalf("%v: %s", tc.err, got)
		}
	}
	packet := d.Packet{}
	_, _, files, err := liveD(t.Context(), failedStructuredRunner{ap.ErrInvalidOutput}, packet, "synthetic-model")
	if !errors.Is(err, ap.ErrInvalidOutput) || len(files["failed-events.jsonl"]) == 0 {
		t.Fatal("invalid response evidence lost", err)
	}
}
