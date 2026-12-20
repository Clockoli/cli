package clockoli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	d "github.com/Clockoli/cli/internal/strategyd"
)

// This optional local audit measures the frozen wire's scheduling pressure.
// The archived bridge is a final snapshot, so task creation and revisions are
// unavailable. No final ownership or reference label enters this simulation.
func TestStrategyVirtualArchive(t *testing.T) {
	root := os.Getenv("CLOCKOLI_VIRTUAL_ARCHIVE")
	if root == "" {
		t.Skip("set CLOCKOLI_VIRTUAL_ARCHIVE to the isolated frozen archive")
	}
	type result struct {
		Week, Mode                                                   string
		Depth, Instructions, MissingText, Calls, ContextTurns, Bytes int
		EstimatedPayloadTokens                                       int
	}
	var results []result
	for _, week := range []string{"2026-01-19", "2026-03-23", "2026-05-25", "2026-06-08", "2026-08-10", "oct"} {
		folder := "final-" + week
		if week == "oct" {
			folder = "final-oct"
		}
		base := filepath.Join(root, folder)
		var index map[string]d.Event
		readJSON := func(path string, dst any) {
			t.Helper()
			b, err := os.ReadFile(path)
			if err != nil || json.Unmarshal(b, dst) != nil {
				t.Fatalf("read frozen archive %s: %v", path, err)
			}
		}
		readJSON(filepath.Join(base, "events.json"), &index)
		texts := map[string]string{}
		var frozenTasks map[string]d.Task
		entries, err := os.ReadDir(base)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			b, err := os.ReadFile(filepath.Join(base, entry.Name(), "request"))
			if err != nil {
				continue
			}
			at := bytes.Index(b, []byte("DATA:\n"))
			if at < 0 {
				t.Fatal("frozen request has no data boundary")
			}
			var packet d.Packet
			if err := json.Unmarshal(b[at+len("DATA:\n"):], &packet); err != nil {
				t.Fatal(err)
			}
			var tasks map[string]d.Task
			if err := json.Unmarshal(packet.Tasks, &tasks); err != nil {
				t.Fatal(err)
			}
			if frozenTasks == nil {
				frozenTasks = tasks
			}
			for _, session := range packet.Sessions {
				for _, turn := range session.Evaluate {
					if prior, ok := texts[turn.ID]; ok && prior != turn.Text {
						t.Fatal("conflicting frozen instruction")
					}
					texts[turn.ID] = turn.Text
				}
			}
		}
		var events []d.Event
		missing := 0
		for id, event := range index {
			text, ok := texts[id]
			if !ok {
				missing++
				continue
			}
			event.Text = text
			// Final session titles can contain later assistant content. Exclude
			// them from this virtual-clock workload measurement.
			event.Titles = nil
			events = append(events, event)
		}
		sort.Slice(events, func(i, j int) bool { return events[i].At < events[j].At })
		var records []d.Record
		for key, task := range frozenTasks {
			for _, interval := range task.Intervals {
				// The final snapshot cannot prove its task title or description
				// existed earlier. Use an opaque placeholder for scheduling only.
				records = append(records, d.Record{Key: key, Title: "Task " + key, Start: interval[0], End: interval[1], Known: interval[0]})
			}
		}
		if len(events) == 0 {
			t.Fatalf("no reconstructed instructions for %s", week)
		}
		start := time.UnixMilli(events[0].At).UTC().Truncate(24 * time.Hour)
		end := time.UnixMilli(events[len(events)-1].At).UTC().Add(24 * time.Hour)
		for _, interval := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 3 * time.Hour, 24 * time.Hour} {
			for _, depth := range []int{2, 5} {
				if depth == 5 && interval != 30*time.Minute {
					continue
				}
				name := fmt.Sprint(interval)
				row := result{Week: week, Mode: name, Depth: depth, Instructions: len(events), MissingText: missing}
				processed := map[string]bool{}
				for tick := start.Add(interval); !tick.After(end); tick = tick.Add(interval) {
					selected := map[string]bool{}
					for _, event := range events {
						if event.At < tick.UnixMilli() && !processed[event.Evidence] {
							selected[event.Evidence] = true
						}
					}
					if len(selected) == 0 {
						continue
					}
					plan, err := d.PrepareIncremental(events, records, selected, tick.Add(-7*24*time.Hour).UnixMilli(), tick.UnixMilli(), depth)
					if err != nil {
						t.Fatal(err)
					}
					if len(plan.Events) != len(selected) {
						t.Fatal("virtual plan lost native instruction")
					}
					for _, packet := range plan.Packets {
						wire := packet.Request()
						row.Calls++
						row.Bytes += len(wire)
						row.EstimatedPayloadTokens += (len(wire) + 3) / 4
						for _, session := range packet.Sessions {
							row.ContextTurns += len(session.Context)
						}
					}
					for evidence := range selected {
						processed[evidence] = true
					}
				}
				results = append(results, row)
			}
		}
	}
	b, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if dest := os.Getenv("CLOCKOLI_VIRTUAL_REPORT"); dest != "" {
		if err := os.WriteFile(dest, append(b, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Log(strings.TrimSpace(string(b)))
	}
}
