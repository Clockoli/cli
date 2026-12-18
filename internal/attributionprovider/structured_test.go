package attributionprovider

import (
	"context"
	"errors"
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
