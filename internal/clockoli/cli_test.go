package clockoli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/pkg/ai"
	"github.com/Clockoli/cli/pkg/heartbeat"
)

func TestOutputAllowlist(t *testing.T) {
	key := []byte("test")
	now := time.Now().UTC()
	h := heartbeat.Heartbeat{AISession: "secret-session", Entity: "/secret/path", LocalFile: "secret-code", UserAgent: "secret-model", Time: float64(now.Unix()), AIPromptLength: 42, AIInputTokens: 123}
	e, ok := projectEvent(key, "hermes", h, now.Add(-time.Minute))
	if !ok || e.Kind != "prompt" || e.SessionID == "" {
		t.Fatal("invalid projection")
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret") || strings.Contains(string(b), "123") && strings.Contains(string(b), "tokens") {
		t.Fatalf("unsafe output: %s", b)
	}
	if e.SessionID != identifier(key, "hermes", h.AISession) {
		t.Fatal("unstable snapshot identity")
	}
}
func TestIncompleteTurnDoesNotInventDuration(t *testing.T) {
	now := time.Now()
	a := projectTurn([]byte("test"), ai.LocalTurn{SessionID: "session", TurnID: "turn", Start: now, Status: "incomplete"})
	if a.ElapsedMS != nil || a.End != nil {
		t.Fatal("invented completion")
	}
	b := projectTurn([]byte("test"), ai.LocalTurn{SessionID: "session", TurnID: "turn", Start: now, End: now.Add(3 * time.Second), Status: "completed"})
	if b.ElapsedMS == nil || *b.ElapsedMS != 3000 {
		t.Fatal("incorrect duration")
	}
}
func TestCLIRejectsLegacyNetworkFlags(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"--api-key", "secret"}, &out, &errOut); code != 2 {
		t.Fatal(code)
	}
	if code := Run([]string{"scan", "--harness", "unknown"}, &out, &errOut); code != 2 {
		t.Fatal(code)
	}
	if code := Run([]string{"version"}, &out, &errOut); code != 0 {
		t.Fatal(code)
	}
}

func TestHelpListsPersistentCommands(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"help", "diagnostics"}, &out, &errOut); code != 0 || errOut.Len() != 0 {
		t.Fatalf("help exit %d", code)
	}
	for _, command := range []string{"scan", "collect", "status", "stats", "diagnose", "version"} {
		if !strings.Contains(out.String(), "clockoli "+command) {
			t.Fatalf("help omitted %s", command)
		}
	}
}

func TestOversizedClaudeRecordProducesPartialReportWithoutLosingNeighbors(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	path := filepath.Join(root, "projects", "fixture", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	line := func(id, timestamp string) string {
		return `{"type":"user","timestamp":"` + timestamp + `","sessionId":"` + id + `","message":{"role":"user","content":"synthetic"}}` + "\n"
	}
	transcript := line("early", "2026-11-25T17:00:00Z") +
		`{"type":"unknown","payload":"` + strings.Repeat("x", 17*1024*1024) + `"}` + "\n" +
		line("late", "2026-11-25T17:00:02Z")
	if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := Run([]string{"scan", "--harness", "claude", "--since", "2026-11-25T00:00:00Z"}, &out, &errOut)
	var report scanReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if code != 1 || len(report.Sources) != 1 || report.Sources[0].State != "partial" ||
		report.Sources[0].Warnings != 1 || len(report.Sources[0].Events) < 2 {
		t.Fatalf("oversized record was not reported as partial with neighbors: exit=%d sources=%d", code, len(report.Sources))
	}
}
