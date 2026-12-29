package ai

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalLifecycleExactAndIncomplete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	data := `{"type":"event_msg","timestamp":"2026-11-25T17:00:00Z","payload":{"type":"task_started","turn_id":"one"}}
{"type":"event_msg","timestamp":"2026-11-25T18:00:00Z","payload":{"type":"task_complete","turn_id":"one"}}
{"type":"event_msg","timestamp":"2026-11-25T18:01:00Z","payload":{"type":"task_started","turn_id":"two"}}
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 11, 25, 17, 30, 0, 0, time.UTC)
	rows, err := readLifecycle(context.Background(), path, codexSessionState{id: "session"}, since)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	for _, row := range rows {
		switch row.TurnID {
		case "one":
			if row.Status != "completed" || row.End.Sub(row.Start) != time.Hour {
				t.Fatal(row)
			}
		case "two":
			if row.Status != "incomplete" || !row.End.IsZero() {
				t.Fatal(row)
			}
		default:
			t.Fatal(row)
		}
	}
}

func TestLocalLifecycleRetainsCompletedTurnOnPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	data := `{"type":"event_msg","timestamp":"2026-11-25T17:00:00Z","payload":{"type":"task_started","turn_id":"one"}}
{"type":"event_msg","timestamp":"2026-11-25T18:00:00Z","payload":{"type":"task_complete","turn_id":"one"}}
{"type":"event_msg",`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := readLifecycle(context.Background(), path, codexSessionState{id: "session"}, time.Time{})
	if err == nil || len(rows) != 1 || rows[0].Status != "completed" {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
}

func TestLocalLifecyclePreservesConcurrentTurnsAndUnknownEvents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	data := `{"type":"event_msg","timestamp":"2026-11-25T17:00:00+01:00","payload":{"type":"task_started","turn_id":"one"}}
{"type":"event_msg","timestamp":"2026-11-25T17:00:00+01:00","payload":{"type":"task_started","turn_id":"one"}}
{"type":"event_msg","timestamp":"2026-11-25T17:00:01+01:00","payload":{"type":"task_started","turn_id":"two"}}
{"type":"event_msg","timestamp":"2026-11-25T17:00:02+01:00","payload":{"type":"future_event","turn_id":"one"}}
{"type":"event_msg","timestamp":"2026-11-25T17:00:03+01:00","payload":{"type":"task_complete","turn_id":"one"}}
{"type":"event_msg","timestamp":"2026-11-25T17:00:04+01:00","payload":{"type":"turn_aborted","turn_id":"two"}}
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err := readLifecycle(context.Background(), path, codexSessionState{id: "session"}, time.Time{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	for _, row := range rows {
		switch row.TurnID {
		case "one":
			if row.Status != "completed" || row.End.Sub(row.Start) != 3*time.Second {
				t.Fatal(row)
			}
		case "two":
			if row.Status != "aborted" || row.End.Sub(row.Start) != 3*time.Second {
				t.Fatal(row)
			}
		default:
			t.Fatal(row)
		}
	}
}
