package terminalui

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestPlainRedirect(t *testing.T) {
	var out bytes.Buffer
	ui := New(&out)
	ui.Stage("GitHub authentication")(nil)
	ui.Stage("Checking write access")(errors.New("unavailable"))
	ui.Bar(1, 4)
	ui.Bar(0, 0)
	got := out.String()
	for _, want := range []string{"[..] GitHub authentication", "[ok] GitHub authentication", "[!] Checking write access", "[######------------------] 1 / 4"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.ContainsAny(got, "\r\x1b") || strings.Contains(got, "0 / 0") {
		t.Fatalf("unexpected control sequence or unknown total: %q", got)
	}
}

func TestNarrowTerminal(t *testing.T) {
	var out bytes.Buffer
	ui := UI{out: &out, cells: 30}
	ui.Title("Clockoli", Active, "Retry pending")
	ui.Field("Repository", "organization/long-repository-name")
	ui.Field("Account", "example")
	ui.Note(Active, "Codex processing 124 requests · 12s elapsed")
	ui.Bar(48, 124)
	for _, line := range strings.Split(out.String(), "\n") {
		if size(line) >= 30 {
			t.Errorf("line wraps at 30 columns: %q", line)
		}
	}
}
