package attributionprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

var ErrAuthenticationRequired = errors.New("attribution provider: Codex login required")

// ErrAuthenticationRejected also establishes that the CLI never produced
// execution evidence, so a reservation can be released for a new login.
var ErrAuthenticationRejected = fmt.Errorf("%w: rejected before execution", ErrAuthenticationRequired)

const maxAuthDiagnosticBytes = 16 << 10

type LoginStatus uint8

const (
	LoginUnknown LoginStatus = iota
	LoginSignedOut
	LoginSignedIn
)

const loginStatusTimeout = 5 * time.Second

// LoginStatus delegates authentication inspection to the configured Codex
// executable. It sends no prompt and discards the CLI output after parsing.
func (p Provider) LoginStatus(ctx context.Context) LoginStatus {
	exe, err := secureExecutable(p.Executable)
	if err != nil {
		return LoginUnknown
	}
	work, err := os.MkdirTemp("", "clockoli-codex-status-")
	if err != nil {
		return LoginUnknown
	}
	defer os.RemoveAll(work)
	ctx, cancel := context.WithTimeout(ctx, loginStatusTimeout)
	defer cancel()
	cmd, err := codexCommand(ctx, exe, "login", "status")
	if err != nil {
		return LoginUnknown
	}
	cmd.Dir = work
	cmd.Env, err = commandEnv(work)
	if err != nil {
		return LoginUnknown
	}
	var output authDiagnostics
	cmd.Stdout, cmd.Stderr = &output, &output
	err = runSandbox(cmd)
	if ctx.Err() != nil {
		return LoginUnknown
	}
	return parseLoginStatus(output.data, err)
}

func parseLoginStatus(output []byte, err error) LoginStatus {
	var exit *exec.ExitError
	for line := range bytes.SplitSeq(output, []byte("\n")) {
		switch string(bytes.TrimSpace(line)) {
		case "Logged in using ChatGPT":
			if err == nil {
				return LoginSignedIn
			}
		case "Not logged in":
			if err == nil || errors.As(err, &exit) && exit.ExitCode() == 1 {
				return LoginSignedOut
			}
		}
	}
	return LoginUnknown
}

func interactiveAuthDiagnostic(message string) bool {
	message = strings.ToLower(message)
	// Exact Codex diagnostics for missing login or a permanent refresh
	// rejection. A bare 401 or a generic refresh error is insufficient.
	for _, detail := range []string{
		"run `codex login` or set codex_api_key",
		"your refresh token has expired. please log out and sign in again",
		"your refresh token was already used. please log out and sign in again",
		"your refresh token was revoked. please log out and sign in again",
		"you have since logged out or signed in to another account. please sign in again",
	} {
		if strings.Contains(message, detail) {
			return true
		}
	}
	return false
}

// Parse only CLI diagnostics, never assistant content. Malformed or
// substantive events make the execution outcome uncertain.
func codexAuthError(stdout, stderr []byte) error {
	required := interactiveAuthDiagnostic(string(stderr))
	uncertain := false
	for line := range bytes.SplitSeq(bytes.TrimSpace(stdout), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var e struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if checkJSON(line, false) != nil || json.Unmarshal(line, &e) != nil {
			uncertain = true
			continue
		}
		switch e.Type {
		case "error", "turn.failed":
			auth := interactiveAuthDiagnostic(e.Message) || interactiveAuthDiagnostic(e.Error.Message)
			required = required || auth
			uncertain = uncertain || !auth
		case "thread.started", "turn.started":
		default:
			uncertain = true
		}
	}
	if !required {
		return nil
	}
	if uncertain {
		return ErrAuthenticationRequired
	}
	return ErrAuthenticationRejected
}

// Keep the end of stderr privately in memory for a terminal diagnostic.
type authDiagnostics struct{ data []byte }

func (d *authDiagnostics) Write(p []byte) (int, error) {
	if len(p) >= maxAuthDiagnosticBytes {
		d.data = append(d.data[:0], p[len(p)-maxAuthDiagnosticBytes:]...)
		return len(p), nil
	}
	if extra := len(d.data) + len(p) - maxAuthDiagnosticBytes; extra > 0 {
		d.data = append(d.data[:0], d.data[extra:]...)
	}
	d.data = append(d.data, p...)
	return len(p), nil
}
