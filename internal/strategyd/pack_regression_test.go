package strategyd

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

func makePackSession(id string, first, count, size int) Session {
	s := Session{ID: id, Titles: []string{}, Context: []Turn{}}
	for i := 0; i < count; i++ {
		s.Evaluate = append(s.Evaluate, Turn{ID: fmt.Sprint("Q", first+i), At: int64(first + i), Text: strings.Repeat("a", size)})
	}
	return s
}

func TestPackBoundedContextAndOneAssignmentPerTurn(t *testing.T) {
	short := makePackSession("S1", 1, 100, 100)
	large := makePackSession("S1", 1, 100, 10000)
	mixed := makePackSession("S1", 1, 100, 100)
	mixed.Evaluate = append(mixed.Evaluate, Turn{ID: "Q101", At: 101, Text: strings.Repeat("b", 50000)})
	for i := 102; i <= 151; i++ {
		mixed.Evaluate = append(mixed.Evaluate, Turn{ID: fmt.Sprint("Q", i), At: int64(i), Text: strings.Repeat("c", 100)})
	}
	for _, tc := range []struct {
		name       string
		sessions   []Session
		limit      int
		maxPackets int
	}{
		{"hundred-short", []Session{short}, 512, 60},
		{"thousand-short", []Session{makePackSession("S1", 1, 1000, 100)}, 512, 600},
		{"hundred-long", []Session{large}, 65536, 25},
		{"hundred-fifty-medium", []Session{makePackSession("S1", 1, 150, 5000)}, 65536, 20},
		{"parallel-long", []Session{makePackSession("S1", 1, 80, 5000), makePackSession("S2", 81, 80, 5000)}, 65536, 20},
		{"mixed-very-long", []Session{mixed}, 65536, 5},
		{"compressed-root", []Session{makePackSession("S1", 1, 120, 5000)}, 65536, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			started := time.Now()
			packets, err := pack([]byte(`{}`), tc.sessions, tc.limit)
			elapsed := time.Since(started)
			runtime.ReadMemStats(&after)
			if err != nil || len(packets) > tc.maxPackets {
				t.Fatalf("packets=%d maximum=%d: %v", len(packets), tc.maxPackets, err)
			}
			wanted, seen := map[string]bool{}, map[string]int{}
			for _, session := range tc.sessions {
				for _, turn := range session.Evaluate {
					wanted[turn.ID] = true
				}
			}
			totalBytes, repeated := 0, 0
			for _, packet := range packets {
				body := encode(packet)
				if len(body) > tc.limit {
					t.Fatalf("oversize packet: %d", len(body))
				}
				totalBytes += len(body)
				for _, session := range packet.Sessions {
					if len(session.Context) > 2 {
						t.Fatalf("unbounded context: %d", len(session.Context))
					}
					repeated += len(session.Context)
					for _, turn := range session.Evaluate {
						seen[turn.ID]++
					}
				}
			}
			for id := range wanted {
				if seen[id] != 1 {
					t.Fatalf("%s classified %d times", id, seen[id])
				}
			}
			t.Logf("packets=%d repeated=%d json=%d wall=%s allocated=%d", len(packets), repeated, totalBytes, elapsed, after.TotalAlloc-before.TotalAlloc)
		})
	}
}

func TestPackCompleteSessionKeepsWireBytes(t *testing.T) {
	s := makePackSession("S1", 1, 2, 40)
	s.Context = []Turn{{ID: "H1", At: 0, Text: "Earlier context"}}
	tasks := []byte(`{"T1":{"title":"Manual card","intervals":[[1,3]]}}`)
	packets, err := pack(tasks, []Session{s}, 65536)
	if err != nil || len(packets) != 1 || !bytes.Equal(encode(packets[0]), encode(Packet{Tasks: tasks, Sessions: []Session{s}})) {
		t.Fatalf("single packet wire changed: %v", err)
	}
}

func TestRejectedSplitTurnNeverBecomesContext(t *testing.T) {
	s := makePackSession("S1", 1, 4, 100)
	packets, err := pack([]byte(`{}`), []Session{s}, 260)
	if err != nil || len(packets) < 3 {
		t.Fatalf("split fixture: %v, %d", err, len(packets))
	}
	p := Plan{Packets: packets, Events: map[string]Event{}, ContextEvents: map[string]Event{}}
	for _, turn := range s.Evaluate {
		p.Events[turn.ID] = Event{Evidence: turn.ID, Text: turn.Text, Unsafe: turn.ID == "Q2"}
	}
	p, err = p.IsolateUnsafe()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Withheld) != 1 || p.Withheld[0] != "Q2" {
		t.Fatalf("rejected identity: %v", p.Withheld)
	}
	for _, packet := range p.Packets {
		for _, session := range packet.Sessions {
			for _, turn := range append(append([]Turn{}, session.Context...), session.Evaluate...) {
				if turn.ID == "Q2" || turn.ID == "HQ2" {
					t.Fatal("rejected turn re-entered later packet")
				}
			}
		}
	}
}
