//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHermesTurnModelCorroboratesCompletedNativeSpan(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	log := `2026-01-01 12:00:00,010 INFO [session] agent.turn_context: conversation turn: session=session model=gpt-5 provider=p platform=tui history=0 msg='ignored'
2026-01-01 12:00:01,005 INFO [session] agent.conversation_loop: API call #1: model=gpt-5 provider=p in=10 out=1 total=11 latency=1.0s
2026-01-01 12:00:02,015 INFO [session] agent.conversation_loop: Turn ended: reason=text_response(finish_reason=stop) model=gpt-5 api_calls=1/300 budget=1/300 session=session
2026-01-01 12:01:00,020 INFO [session] agent.turn_context: conversation turn: session=session model=gpt-5-mini provider=p platform=tui history=2 msg='ignored'
2026-01-01 12:01:01,005 INFO [session] agent.conversation_loop: API call #2: model=gpt-5-mini provider=p in=10 out=1 total=11 latency=1.0s
2026-01-01 12:01:02,015 INFO [session] agent.conversation_loop: Turn ended: reason=text_response(finish_reason=stop) model=gpt-5-mini api_calls=1/300 budget=1/300 session=session
2026-01-01 12:02:00,010 INFO [session] agent.turn_context: conversation turn: session=session model=gpt-5 provider=p platform=tui history=4 msg='ignored'
2026-01-01 12:02:01,005 INFO [session] agent.conversation_loop: API call #1: model=gpt-5-mini provider=p in=10 out=1 total=11 latency=1.0s
2026-01-01 12:02:02,015 INFO [session] agent.conversation_loop: Turn ended: reason=text_response(finish_reason=stop) model=gpt-5 api_calls=1/300 budget=1/300 session=session
2026-01-01 12:03:00,010 INFO [session] agent.turn_context: conversation turn: session=session model=gpt-5 provider=p platform=tui history=6 msg='ignored'
2026-01-01 12:03:02,015 INFO [session] agent.conversation_loop: Turn ended: reason=text_response(finish_reason=stop) model=gpt-5 api_calls=1/300 budget=1/300 session=session
`
	if err := os.WriteFile(filepath.Join(dir, "logs", "agent.log"), []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	want := []string{"gpt-5", "gpt-5-mini", "", ""}
	var spans []HermesInterval
	for i := range want {
		at := start.Add(time.Duration(i) * time.Minute).UnixMilli()
		spans = append(spans, HermesInterval{SessionID: "session", Start: at, End: at + 2000, logTurn: true})
	}
	applyHermesTurnModels(context.Background(), filepath.Join(dir, "state.db"), spans)
	for i, model := range want {
		if spans[i].Model != model || spans[i].End-spans[i].Start != 2000 {
			t.Errorf("span %d: model=%q, duration=%d", i, spans[i].Model, spans[i].End-spans[i].Start)
		}
	}
}
