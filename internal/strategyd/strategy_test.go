package strategyd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTrackerIndependentSession(t *testing.T) {
	var records []Record
	for i, title := range []string{"Plan a field survey", "Edit a film", "Prepare a release", "Audit spending", "Hold interviews"} {
		records = append(records, Record{Key: fmt.Sprint(i), Title: title, Start: 1, End: 21, Known: 21, Metadata: map[string]string{"local": "private"}})
	}
	records = append(records, records[0])
	records = append(records, Record{Key: "5", Title: "inactive", Start: 30, End: 40})
	events := []Event{
		{Agent: "generic", Root: "a", Session: "a", Evidence: "first", At: 2, Text: "original"},
		{Agent: "generic", Root: "a", Session: "a", Evidence: "a", At: 10, Text: "continue"},
		{Agent: "second", Root: "a", Session: "a", Evidence: "b", At: 11, Text: "continue"},
		{Agent: "generic", Root: "a", Session: "child", Evidence: "c", At: 12, Text: "continue"},
		{Agent: "generic", Root: "a", Session: "child", Evidence: "d", At: 13, Text: "continue"},
	}
	p, err := Prepare(events, records, 10, 20)
	if err != nil || len(p.Packets) != 1 || len(p.Keys) != 5 || len(p.Events) != 4 {
		t.Fatal(err)
	}
	b := p.Packets[0]
	raw := b.Request()
	if len(b.Sessions) != 2 || len(b.Sessions[0].Context) != 1 || bytes.Contains(raw, []byte("private")) || bytes.Count(raw, []byte("[[10,20]]")) != 5 {
		t.Fatal(string(raw))
	}
	v, err := b.Validate([]byte(`{"sessions":[{"id":"S1","primary":"T2","exceptions":[["Q3","Q3","T1+T3"]]},{"id":"S2","primary":null,"exceptions":[["Q2","Q2","T2"]]}]}`))
	if err != nil || v["Q1"] != "T2" || v["Q2"] != "T2" || v["Q3"] != "T1+T3" || v["Q4"] != "T2" {
		t.Fatal(v, err)
	}
	if !b.SameLayout(bytes.ReplaceAll(raw, []byte("continue"), []byte("different"))) || b.SameLayout(bytes.ReplaceAll(raw, []byte("Q3"), []byte("Q2"))) {
		t.Fatal("invalid downstream guard")
	}
	if p, err = Prepare(events, nil, 10, 20); err != nil || len(p.Packets) != 0 {
		t.Fatal("empty catalog")
	}
	if _, err = Prepare(append(events, events[1]), records, 10, 20); err == nil {
		t.Fatal("duplicate observation")
	}
}

func TestRejectInvalidSession(t *testing.T) {
	b := Packet{Tasks: json.RawMessage(`{"T1":{}}`), Sessions: []Session{{ID: "S1", Evaluate: []Turn{{ID: "Q3"}, {ID: "Q1"}}}}}
	good := `{"sessions":[{"id":"S1","primary":null,"exceptions":[["Q3","Q1","unresolved"]]}]}`
	if _, err := b.Validate([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		good + good, "null", "{}", `{"sessions":[]}`,
		strings.Replace(good, "S1", "S2", 1), strings.Replace(good, "Q1", "H1", 1),
		strings.Replace(good, "Q3", "Q1", 1), strings.Replace(good, "unresolved", "T2", 1),
		strings.Replace(good, "unresolved", "T1+T1", 1), strings.Replace(good, "unresolved", "T1+unrelated", 1),
		strings.Replace(good, "null", `"T1+T1"`, 1), strings.Replace(good, `"primary":null,`, "", 1),
		strings.Replace(good, `"id":`, `"id":"S1","id":`, 1),
		strings.Replace(good, `"Q3","Q1"`, `"Q1","Q3"`, 1),
		strings.Replace(good, `"unresolved"`, `"unresolved"],["Q1","Q1","T1"`, 1),
	} {
		if _, err := b.Validate([]byte(bad)); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestOrderedLongSession(t *testing.T) {
	var s Session
	s.ID = "S1"
	s.Context = []Turn{}
	for i := range 61 {
		s.Evaluate = append(s.Evaluate, Turn{fmt.Sprint("Q", i), int64(i), strings.Repeat("x", 100)})
	}
	packets, err := pack([]byte("{}"), []Session{s}, 512)
	if err != nil || len(packets) < 2 {
		t.Fatal(err)
	}
	n := 0
	for _, p := range packets {
		if len(encode(p)) > 512 || len(p.Sessions) != 1 {
			t.Fatal("oversize")
		}
		for _, v := range p.Sessions[0].Evaluate {
			if v != s.Evaluate[n] {
				t.Fatal("reordered")
			}
			n++
		}
	}
	if n != 61 {
		t.Fatal(n)
	}
	if _, err = pack([]byte("{}"), []Session{s}, 110); err == nil {
		t.Fatal("silently truncated")
	}
}

func TestCompressionAndRepeat(t *testing.T) {
	a := []*message{{id: 1, role: "user", body: "again"}, {id: 2, role: "assistant", body: "ok"}}
	b := []*message{{id: 3, role: "user", body: "again", at: 3}, {id: 4, role: "assistant", body: "ok", at: 3.01}, {id: 5, role: "user", body: "again", at: 4}}
	for _, m := range append(a, b...) {
		m.identify("")
	}
	copies := map[int64]int64{}
	carried(a, b, 3, copies)
	if len(copies) != 1 || copies[3] != 1 {
		t.Fatal(copies)
	}
	copies = map[int64]int64{}
	carried(a, b[2:], 3, copies)
	if len(copies) != 0 {
		t.Fatal(copies)
	}
}

func TestNormalization(t *testing.T) {
	line := "a sufficiently long line"
	if x := Normalize(strings.Repeat(line+" ", 3), "hermes", strings.Repeat(line+"\n", 3)); x != line+" [×3 lines] " {
		t.Fatal(x)
	}
	if x := Normalize("<in-app-browser-context>ignored</in-app-browser-context> ## My request: keep", "codex", ""); x != "keep" {
		t.Fatal(x)
	}
	if !Wrapper("<turn_aborted>aborted</turn_aborted>") || Wrapper("<user_action>review</user_action>") {
		t.Fatal("wrapper")
	}
}
