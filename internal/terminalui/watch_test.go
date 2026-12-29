package terminalui

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestWatchRedirectEmitsOnePlainSnapshot(t *testing.T) {
	var out bytes.Buffer
	frames := 0
	err := Watch(context.Background(), &out, func(ui UI) error {
		frames++
		ui.Progress(7, 10, "7 / 10 verified")
		return nil
	})
	if err != nil || frames != 1 || !strings.Contains(out.String(), "7 / 10 verified") || strings.ContainsAny(out.String(), "\x1b\r") {
		t.Fatalf("redirected watch: frames=%d, output=%q, err=%v", frames, out.String(), err)
	}
}

func TestWatchFrameReservesPromptAndCursorRows(t *testing.T) {
	frame := "Clockoli\n" + strings.Repeat("counter\n", 21) + "\nLast publication\n"
	lines := fitWatchFrame(frame, 24)
	if len(lines) != 22 || lines[0] != "Clockoli" || !strings.Contains(lines[len(lines)-1], "enlarge terminal") {
		t.Fatalf("frame exceeds viewport: %+v", lines)
	}
	frame = "Clockoli\n" + strings.Repeat("counter\n", 20) + "\nLast publication\n"
	lines = fitWatchFrame(frame, 24)
	if len(lines) != 22 || lines[len(lines)-1] != "Last publication" {
		t.Fatalf("compact frame lost status: %+v", lines)
	}
}
