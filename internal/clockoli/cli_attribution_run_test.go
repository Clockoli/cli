package clockoli

import (
	"bytes"
	"strings"
	"testing"
)

func TestAttributionRunIsTheNormalBatchEntryPoint(t *testing.T) {
	var out, diag bytes.Buffer
	if code := Run([]string{"attribution", "run"}, &out, &diag); code != 2 {
		t.Fatalf("missing required inputs returned %d: %q", code, diag.String())
	}
	if strings.Contains(diag.String(), "unavailable") || strings.Contains(diag.String(), "Use attribution reconcile") {
		t.Fatal("normal batch engine is still disabled")
	}
	out.Reset()
	diag.Reset()
	if code := Run([]string{"help", "diagnostics"}, &out, &diag); code != 0 || !strings.Contains(out.String(), "attribution run --db") || strings.Contains(out.String(), "run (disabled") {
		t.Fatal("help does not describe the integrated batch command")
	}
}
