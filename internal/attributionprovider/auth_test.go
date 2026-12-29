package attributionprovider

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

const expiredCodexFixture = "Your access token could not be refreshed because your refresh token has expired. Please log out and sign in again."

func TestCodexAuthDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stderr string
		events string
		want   error
	}{
		{"missing", "Error: Run `codex login` or set CODEX_API_KEY.", "", ErrAuthenticationRejected},
		{"expired", "", `{"type":"turn.started"}` + "\n" + `{"type":"turn.failed","error":{"message":"` + expiredCodexFixture + `"}}`, ErrAuthenticationRejected},
		{"temporary refresh error", "Temporary failure contacting token refresh server", "", nil},
		{"generic authorization failure", "401 Unauthorized", "", nil},
		{"untrusted model text", "", `{"type":"item.completed","item":{"text":"` + expiredCodexFixture + `"}}`, nil},
		{"possible usage", expiredCodexFixture, `{"type":"turn.completed"}`, ErrAuthenticationRequired},
		{"earlier uncertain error", expiredCodexFixture, `{"type":"error","message":"connection reset"}`, ErrAuthenticationRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexAuthError([]byte(tc.events), []byte(tc.stderr)); got != tc.want {
				t.Fatalf("auth error = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStructuredCodexAuthenticationFailure(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix shell fixture")
	}
	for _, tc := range []struct {
		name, diagnostic, exit string
		want                   error
	}{
		{"expired", expiredCodexFixture, "exit 1", ErrAuthenticationRejected},
		{"refresh unavailable", "Transient token refresh failure; retrying", "exit 1", ErrFailed},
		{"structured failure with exit zero", expiredCodexFixture, "exit 0", ErrAuthenticationRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "codex")
			message, _ := json.Marshal(tc.diagnostic)
			script := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"thread.started\"}' '{\"type\":\"turn.started\"}' " +
				"'{\"type\":\"turn.failed\",\"error\":{\"message\":" + string(message) + "}}'\n" + tc.exit + "\n"
			if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			r, err := (Provider{Executable: exe, Model: "synthetic-model"}).RunStructured(t.Context(),
				BatchRequest{Consent: true, Prompt: []byte("DATA:\n{}")}, []byte(`{"type":"object"}`))
			if !errors.Is(err, tc.want) || len(r.Response) != 0 || r.Usage.InputTokens != 0 {
				t.Fatalf("got %v and usage %+v, want %v", err, r.Usage, tc.want)
			}
		})
	}
}
