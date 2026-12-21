//go:build darwin

package attributionprovider

import (
	"context"
	"slices"
	"testing"
)

func TestInferenceCommandModelSelection(t *testing.T) {
	for _, tc := range []struct {
		name, model   string
		wantModelFlag bool
	}{
		{"cli default", CodexCLIDefaultModel, false},
		{"configured model", "synthetic-model", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command, err := sandboxedCommand(context.Background(), "codex", "/private/empty", tc.model, "/private/schema")
			if err != nil {
				t.Fatal(err)
			}
			args := command.Args
			index := slices.Index(args, "--model")
			if tc.wantModelFlag {
				if index < 0 || index+1 >= len(args) || args[index+1] != tc.model {
					t.Fatalf("configured model must be explicit: %q", args)
				}
			} else if index >= 0 || slices.Contains(args, tc.model) {
				t.Fatalf("CLI default must not be passed as a model: %q", args)
			}
			for _, flag := range []string{"--sandbox", "read-only", "--ephemeral", "--ignore-user-config", "--json", "--output-schema"} {
				if !slices.Contains(args, flag) {
					t.Fatalf("missing safety flag %q: %q", flag, args)
				}
			}
		})
	}
}

// If Codex stops being ephemeral, its own classification sessions become
// discoverable historical sources. Keep this invariant tied to the actual
// executable argument vector rather than a guessed path/time exclusion.
func TestInferenceCommandDoesNotPersistDiscoverableSessions(t *testing.T) {
	command, err := sandboxedCommand(context.Background(), "codex", "/private/empty", "synthetic-model", "/private/schema")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, arg := range command.Args {
		if arg == "--ephemeral" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("Codex inference must be ephemeral; found %d --ephemeral flags", count)
	}
}
