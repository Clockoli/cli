package clockoli

import (
	"bytes"
	"encoding/json"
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
