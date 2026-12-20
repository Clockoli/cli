package attributionprovider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestStructuredNoTools(t *testing.T) {
	data := `{"type":"thread.started"}
{"type":"turn.started"}
{"type":"item.completed","item":{"type":"agent_message","text":"{}"}}
{"type":"turn.completed","usage":{"input_tokens":5,"output_tokens":2}}`
	if x, e := StructuredEvents([]byte(data)); e != nil || x.Usage.OutputTokens != 2 {
		t.Fatal(e)
	}
	for _, bad := range []string{strings.Replace(data, "agent_message", "command_execution", 1), data + "\n" + data, strings.Replace(data, "{}", "invalid", 1)} {
		if _, e := StructuredEvents([]byte(bad)); e == nil {
			t.Fatal(bad)
		}
	}
	if _, e := (Provider{}).RunStructured(context.Background(), BatchRequest{}, nil); !errors.Is(e, ErrConsentRequired) {
		t.Fatal(e)
	}
	args := restrictedArgs(invocationArgs("work", "model", "schema"))
	if args[len(args)-1] != "-" || !strings.Contains(strings.Join(args, " "), "--disable shell_tool --disable unified_exec") {
		t.Fatal(args)
	}
}

func TestStructuredInvalidOutputKeepsBoundedLocalEvidence(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix shell fixture")
	}
	exe := filepath.Join(t.TempDir(), "inert-provider")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s\\n' '{\"type\":\"thread.started\"}' '{\"type\":\"turn.started\"}' '{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r, err := (Provider{Executable: exe, Model: "synthetic-model"}).RunStructured(t.Context(), BatchRequest{Consent: true, Prompt: []byte("DATA:\n{}")}, []byte(`{"type":"object"}`))
	if !errors.Is(err, ErrInvalidOutput) || len(r.Events) == 0 || len(r.Response) != 0 || r.Usage.InputTokens != 0 {
		t.Fatalf("invalid output was not isolated: %v %+v", err, r.Usage)
	}
}

func TestStructuredNonzeroExitCannotBecomeSuccess(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix shell fixture")
	}
	exe := filepath.Join(t.TempDir(), "inert-provider")
	script := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"thread.started\"}' '{\"type\":\"turn.started\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{}\"}}' '{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}'\nexit 3\n"
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	r, err := (Provider{Executable: exe, Model: "synthetic-model"}).RunStructured(t.Context(), BatchRequest{Consent: true, Prompt: []byte("DATA:\n{}")}, []byte(`{"type":"object"}`))
	if !errors.Is(err, ErrFailed) || len(r.Events) == 0 || r.Usage.InputTokens != 3 {
		t.Fatalf("nonzero exit accepted or receipt lost: %v %+v", err, r.Usage)
	}
}
