package attributionprovider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var ErrAuthenticationRequired = errors.New("attribution provider: Codex login required")

// ErrAuthenticationRejected also establishes that the CLI never produced
// execution evidence, so a reservation can be released for a new login.
var ErrAuthenticationRejected = fmt.Errorf("%w: rejected before execution", ErrAuthenticationRequired)

const maxAuthDiagnosticBytes = 16 << 10

// CodexCredentialRevision checks only file metadata. The isolated Codex
// invocation uses the default file store under HOME, without CODEX_HOME or
// user-config overrides. Never read or persist credentials.
func CodexCredentialRevision() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	info, err := os.Stat(filepath.Join(home, ".codex", "auth.json"))
	switch {
	case os.IsNotExist(err):
		return "missing"
	case err != nil || !info.Mode().IsRegular():
		return ""
	default:
		return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
	}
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
