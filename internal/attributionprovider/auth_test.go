package attributionprovider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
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

func TestCodexLoginStatusInvokesOnlySupportedCommand(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix shell fixture")
	}
	for _, tc := range []struct {
		name, response string
		want           LoginStatus
	}{
		{"signed in", "printf 'Logged in using ChatGPT\\n' >&2", LoginSignedIn},
		{"signed out", "printf 'Not logged in\\n' >&2; exit 1", LoginSignedOut},
		{"unrecognized", "printf 'login status unavailable\\n' >&2; exit 1", LoginUnknown},
		{"error despite signed in output", "printf 'Logged in using ChatGPT\\n' >&2; exit 2", LoginUnknown},
		{"API key is not a ChatGPT login", "printf 'Logged in using an API key\\n' >&2", LoginUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "codex")
			script := "#!/bin/sh\n[ \"$#\" -eq 2 ] && [ \"$1\" = login ] && [ \"$2\" = status ] || exit 3\n" +
				"if IFS= read -r prompt; then exit 4; fi\n" + tc.response + "\n"
			if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if got := (Provider{Executable: exe}).LoginStatus(t.Context()); got != tc.want {
				t.Fatalf("login status = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCodexLoginStatusHonorsDeadline(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix shell fixture")
	}
	exe := filepath.Join(t.TempDir(), "codex")
	script := "#!/bin/sh\nprintf 'Logged in using ChatGPT\\n' >&2\nsleep 30\n"
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if got := (Provider{Executable: exe}).LoginStatus(ctx); got != LoginUnknown || time.Since(start) > 3*time.Second {
		t.Fatalf("login status did not fail closed on deadline: %v after %v", got, time.Since(start))
	}
}
