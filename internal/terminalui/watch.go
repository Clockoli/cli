package terminalui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Watch redraws only the lines occupied by status. Redirected output gets a
// single ordinary snapshot, and interruption leaves the last frame in place.
func Watch(ctx context.Context, out io.Writer, render func(UI) error) error {
	ui := New(out)
	if !ui.redraw {
		return render(ui)
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	previous := 0
	for {
		if ctx.Err() != nil {
			return nil
		}
		ui = New(out)
		var frame bytes.Buffer
		ui.out = &frame
		if err := render(ui); err != nil {
			frame.Reset()
			ui.Note(Failure, err.Error())
		}
		// Keep the exit hint visible, including when the activity must
		// be clipped on a short terminal.
		lines := fitWatchFrame(frame.String(), ui.rows-1)
		footer := "Ctrl+C — exit view · Tracking continues"
		if size(footer) >= ui.cells {
			footer = "Ctrl+C — tracking continues"
		}
		if size(footer) >= ui.cells {
			footer = "Ctrl+C — exit view"
		}
		lines = append(lines, footer)
		if previous > 0 {
			// Move to column one on the first line of the previous frame.
			if _, err := fmt.Fprintf(out, "\x1b[%dF\x1b[J", previous); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(out, strings.Join(lines, "\n")); err != nil {
			return err
		}
		previous = len(lines)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Leave room for the shell command and the cursor below the frame. Otherwise
// the final newline can scroll a full terminal before the next redraw.
func fitWatchFrame(frame string, rows int) []string {
	lines := strings.Split(strings.TrimSuffix(frame, "\n"), "\n")
	limit := rows - 2
	if limit > 0 && len(lines) > limit {
		lines = slices.DeleteFunc(lines, func(line string) bool { return line == "" })
		if len(lines) > limit {
			lines = append(lines[:limit-1], "More status below · enlarge terminal")
		}
	}
	return lines
}
