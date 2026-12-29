// Package strategyd builds retrospective conversation requests. It has no
// access to files, agent credentials, labels, or the inference transport.
package strategyd

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

//go:embed prompt
var prompt string

//go:embed schema.json
var Schema string

func Prefix() string { return prompt + "DATA:\n" }

type Record struct {
	Key, Title, Description string
	Start, End, Known       int64
	Open                    bool // Live timer: terminal end is not yet a stable catalog dependency.
	Metadata                map[string]string
}
type Task struct {
	Title       string     `json:"title"`
	Intervals   [][2]int64 `json:"intervals"`
	Description string     `json:"description,omitempty"`
}
type Event struct {
	Agent, Root, Session, Evidence string
	Source                         string `json:"-"`
	Text                           string `json:"-"`
	At, Ordinal                    int64
	Supplemental                   bool
	ContextOnly, Excluded          bool
	Unsafe                         bool     `json:"-"`
	Titles                         []string `json:"-"`
}
type Turn struct {
	ID   string
	At   int64
	Text string
}

func (t Turn) MarshalJSON() ([]byte, error) { return encode([]any{t.ID, t.At, t.Text}), nil }
func (t *Turn) UnmarshalJSON(raw []byte) error {
	var fields []json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 3 || json.Unmarshal(fields[0], &t.ID) != nil || json.Unmarshal(fields[1], &t.At) != nil || json.Unmarshal(fields[2], &t.Text) != nil || t.ID == "" {
		return errors.New("invalid semantic turn")
	}
	return nil
}

type Session struct {
	ID       string   `json:"id"`
	Titles   []string `json:"titles"`
	Context  []Turn   `json:"contextOnly"`
	Evaluate []Turn   `json:"evaluate"`
}
type Packet struct {
	Tasks    json.RawMessage `json:"tasks"`
	Sessions []Session       `json:"sessions"`
}
type Plan struct {
	Keys            []string
	Events          map[string]Event
	ContextEvents   map[string]Event
	Packets         []Packet
	Withheld        []string
	WithheldContext []string
	Reduced         map[string]Reduction
}

type Reduction struct {
	OriginalBytes int    `json:"original_bytes"`
	SentBytes     int    `json:"sent_bytes"`
	OriginalSHA   string `json:"original_sha256"`
	SentSHA       string `json:"sent_sha256"`
}

const packetByteLimit = (258400 - 8573 - 6000) * 100 / 35

func cutPrefix(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func cutSuffix(s string, n int) string {
	if n >= len(s) {
		return s
	}
	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// A candidate-independent representative keeps the beginning, center and
// end of an exceptional instruction. The full sanitized text remains in its
// native source; only the model wire is reduced.
func representative(text string, budget int) (string, bool) {
	const marker = "\n[omitted portion of user-supplied technical evidence]\n"
	if len(text) <= budget {
		return text, true
	}
	if budget < 256 {
		return "", false
	}
	available := budget - 2*len(marker)
	if available < 128 {
		return "", false
	}
	head := cutPrefix(text, available/4)
	middleStart := (len(text) - available/4) / 2
	for middleStart < len(text) && !utf8.RuneStart(text[middleStart]) {
		middleStart++
	}
	if middleStart < len(head) {
		middleStart = len(head)
	}
	middle := cutPrefix(text[middleStart:], available/4)
	tail := cutSuffix(text, available-len(head)-len(middle))
	return head + marker + middle + marker + tail, true
}

func reduceOversized(tasks []byte, sessions []Session, limit int, p *Plan) []Session {
	result := make([]Session, 0, len(sessions))
	for _, session := range sessions {
		kept := make([]Turn, 0, len(session.Evaluate))
		for _, turn := range session.Evaluate {
			minimal := session
			minimal.Context = []Turn{}
			minimal.Evaluate = []Turn{{turn.ID, turn.At, ""}}
			budget := limit - len(encode(Packet{tasks, []Session{minimal}}))
			minimal.Evaluate[0] = turn
			if len(encode(Packet{tasks, []Session{minimal}})) > limit {
				original := turn.Text
				fit := false
				for size := budget; size >= 256; size = size * 3 / 4 {
					candidate, ok := representative(original, size)
					if !ok {
						break
					}
					turn.Text = candidate
					minimal.Evaluate[0].Text = candidate
					if len(encode(Packet{tasks, []Session{minimal}})) <= limit {
						fit = true
						break
					}
				}
				if !fit {
					p.Withheld = append(p.Withheld, turn.ID)
					continue
				}
				p.Reduced[turn.ID] = Reduction{OriginalBytes: len(original), SentBytes: len(turn.Text), OriginalSHA: fmt.Sprintf("%x", sha256.Sum256([]byte(original))), SentSHA: fmt.Sprintf("%x", sha256.Sum256([]byte(turn.Text)))}
			}
			kept = append(kept, turn)
		}
		session.Evaluate = kept
		if len(kept) != 0 {
			result = append(result, session)
		}
	}
	return result
}

// IsolateUnsafe keeps native identities of individually untransmittable
// turns while preparing independent safe instructions in their original
// logical conversations. It never converts a failed safety check into consent.
func (p Plan) IsolateUnsafe() (Plan, error) {
	if len(p.Packets) == 0 {
		withheld := make(map[string]bool, len(p.Withheld))
		for _, id := range p.Withheld {
			withheld[id] = true
		}
		for i := 1; i <= len(p.Events); i++ {
			id := fmt.Sprint("Q", i)
			e := p.Events[id]
			if !withheld[id] && (e.Unsafe || !safeText(e.Text)) {
				p.Withheld = append(p.Withheld, id)
			}
		}
		withheldContext := make(map[string]bool, len(p.WithheldContext))
		for _, id := range p.WithheldContext {
			withheldContext[id] = true
		}
		for i := 1; i <= len(p.ContextEvents); i++ {
			id := fmt.Sprint("H", i)
			e := p.ContextEvents[id]
			if !withheldContext[id] && (e.Unsafe || !safeText(e.Text)) {
				p.WithheldContext = append(p.WithheldContext, id)
			}
		}
		return p, nil
	}
	allSafe := true
	for _, packet := range p.Packets {
		if !packet.SafeForTransmission() {
			allSafe = false
			break
		}
	}
	for _, event := range p.Events {
		if event.Unsafe {
			allSafe = false
			break
		}
	}
	for _, event := range p.ContextEvents {
		if event.Unsafe {
			allSafe = false
			break
		}
	}
	if allSafe {
		return p, nil
	}
	var sessions []Session
	for _, packet := range p.Packets {
		for _, session := range packet.Sessions {
			clean := session
			clean.Context = make([]Turn, 0, len(session.Context))
			clean.Evaluate = make([]Turn, 0, len(session.Evaluate))
			for _, turn := range session.Context {
				event, found := p.ContextEvents[turn.ID]
				if strings.HasPrefix(turn.ID, "HQ") {
					event, found = p.Events[strings.TrimPrefix(turn.ID, "H")]
				}
				if found && !event.Unsafe && safeText(turn.Text) {
					clean.Context = append(clean.Context, turn)
				} else {
					if !strings.HasPrefix(turn.ID, "HQ") {
						p.WithheldContext = append(p.WithheldContext, turn.ID)
					}
				}
			}
			for _, turn := range session.Evaluate {
				if !p.Events[turn.ID].Unsafe && safeText(turn.Text) {
					clean.Evaluate = append(clean.Evaluate, turn)
				} else {
					p.Withheld = append(p.Withheld, turn.ID)
				}
			}
			if len(clean.Evaluate) > 0 {
				sessions = append(sessions, clean)
			}
		}
	}
	if len(sessions) == 0 {
		p.Packets = nil
		return p, nil
	}
	packets, err := pack(p.Packets[0].Tasks, sessions, packetByteLimit-len(Prefix()))
	if err != nil {
		return p, err
	}
	p.Packets = packets
	return p, nil
}

func encode(v any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		panic(err)
	} // closed wire types
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

func (p Packet) Request() []byte { return append([]byte(Prefix()), encode(p)...) }
func catalog(records []Record, start, end int64) ([]string, []byte, error) {
	latest := map[string]Record{}
	intervals := map[string]map[[2]int64]bool{}
	var keys []string
	for _, r := range records {
		if r.Key == "" || r.End <= r.Start {
			return nil, nil, errors.New("invalid time entry")
		}
		if prev, ok := latest[r.Key]; !ok || r.Known > prev.Known || r.Known == prev.Known && (r.End > prev.End || r.End == prev.End && r.Start > prev.Start) {
			latest[r.Key] = r
		}
		if r.Start >= end || r.End <= start {
			continue
		}
		if intervals[r.Key] == nil {
			keys = append(keys, r.Key)
			intervals[r.Key] = map[[2]int64]bool{}
		}
		intervals[r.Key][[2]int64{max(start, r.Start), min(end, r.End)}] = true

	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		r := latest[k]
		t := Task{Title: r.Title, Description: r.Description}
		for x := range intervals[k] {
			t.Intervals = append(t.Intervals, x)
		}
		sort.Slice(t.Intervals, func(i, j int) bool {
			a, b := t.Intervals[i], t.Intervals[j]
			return a[0] < b[0] || a[0] == b[0] && a[1] < b[1]
		})
		if i > 0 {
			buf.WriteByte(',')
		}
		fmt.Fprintf(&buf, "\"T%d\":", i+1)
		buf.Write(encode(t))
	}
	buf.WriteByte('}')
	return keys, buf.Bytes(), nil
}

// PrepareChronological excludes metadata versions and time entries that were
// unavailable at the processing point. Retrospective Prepare deliberately
// retains its frozen completed-period semantics.
func PrepareChronological(events []Event, records []Record, start, end, asOf int64) (Plan, error) {
	if asOf < start {
		return Plan{}, errors.New("processing point before period")
	}
	visible := make([]Record, 0, len(records))
	for _, r := range records {
		if r.Known > asOf || r.Start >= asOf {
			continue
		}
		if r.End > asOf {
			r.End = asOf
		}
		visible = append(visible, r)
	}
	return Prepare(events, visible, start, min(end, asOf))
}

func Prepare(events []Event, records []Record, start, end int64) (Plan, error) {
	keys, body, err := catalog(records, start, end)
	p := Plan{Keys: keys, Events: map[string]Event{}, ContextEvents: map[string]Event{}, Withheld: []string{}, WithheldContext: []string{}, Reduced: map[string]Reduction{}}
	if err != nil {
		return p, err
	}
	events = append([]Event(nil), events...)
	// Late eligibility additions retain existing identifiers. Conversation
	// order is independently chronological, including these additions.
	sort.SliceStable(events, func(i, j int) bool {
		a, b := events[i], events[j]
		if a.Supplemental != b.Supplemental {
			return b.Supplemental
		}
		if a.Supplemental && a.Ordinal != b.Ordinal {
			return a.Ordinal < b.Ordinal
		}
		if a.At != b.At {
			return a.At < b.At
		}
		if a.Agent != b.Agent {
			return a.Agent < b.Agent
		}
		if a.Session != b.Session {
			return a.Session < b.Session
		}
		if a.Ordinal != b.Ordinal {
			return a.Ordinal < b.Ordinal
		}
		return a.Evidence < b.Evidence
	})
	type group struct{ agent, root string }
	by := map[group]*Session{}
	var order []group
	seen := map[string]bool{}
	for _, e := range events {
		if e.At < start || e.At >= end {
			continue
		}
		if e.Evidence == "" || e.Root == "" || seen[e.Evidence] {
			return p, errors.New("invalid or duplicate native identity")
		}
		seen[e.Evidence] = true
		k := group{e.Agent, e.Root}
		s := by[k]
		if s == nil {
			order = append(order, k)
			s = &Session{ID: fmt.Sprint("S", len(order)), Titles: append([]string{}, e.Titles...), Context: []Turn{}}
			by[k] = s
		}
		id := fmt.Sprint("Q", len(p.Events)+1)
		p.Events[id] = e
		s.Evaluate = append(s.Evaluate, Turn{id, e.At, e.Text})
	}
	contextBy := map[group][]Event{}
	for _, e := range events {
		if s := by[group{e.Agent, e.Root}]; s != nil && e.At < start {
			s.Context = append(s.Context, Turn{"", e.At, e.Text})
			contextBy[group{e.Agent, e.Root}] = append(contextBy[group{e.Agent, e.Root}], e)
		}
	}
	var sessions []Session
	h := 0
	for _, k := range order {
		s := by[k]
		sort.SliceStable(s.Context, func(i, j int) bool { return s.Context[i].At < s.Context[j].At })
		context := contextBy[k]
		sort.SliceStable(context, func(i, j int) bool { return context[i].At < context[j].At })
		for i := range s.Context {
			h++
			s.Context[i].ID = fmt.Sprint("H", h)
			p.ContextEvents[s.Context[i].ID] = context[i]
		}
		sort.SliceStable(s.Evaluate, func(i, j int) bool {
			a, b := s.Evaluate[i], s.Evaluate[j]
			ai, _ := strconv.Atoi(a.ID[1:])
			bi, _ := strconv.Atoi(b.ID[1:])
			return a.At < b.At || a.At == b.At && ai < bi
		})
		sessions = append(sessions, *s)
	}
	if len(keys) == 0 {
		return p, nil
	}
	limit := packetByteLimit - len(Prefix())
	sessions = reduceOversized(body, sessions, limit, &p)
	p.Packets, err = pack(body, sessions, limit)
	return p, err
}

func pack(tasks []byte, sessions []Session, limit int) ([]Packet, error) {
	var result []Packet
	current := Packet{Tasks: tasks}
	fits := func(s Session) bool { return len(encode(Packet{tasks, []Session{s}})) <= limit }
	// Split sessions carry at most two adjacent earlier user turns and spend
	// at most a quarter of the packet on repeated context. A complete session
	// still takes the original path above, preserving its exact wire bytes.
	context := func(history []Turn) []Turn {
		budget := min(limit/4, 32<<10)
		var selected []Turn
		used := 0
		for i := len(history) - 1; i >= 0 && len(selected) < 2; i-- {
			cost := len(encode(history[i])) + 1
			if used+cost > budget {
				break
			}
			selected = append(selected, history[i])
			used += cost
		}
		for i, j := 0, len(selected)-1; i < j; i, j = i+1, j-1 {
			selected[i], selected[j] = selected[j], selected[i]
		}
		return selected
	}
	add := func(s Session) {
		if n := len(current.Sessions); n > 0 && (current.Sessions[n-1].ID == s.ID || len(encode(Packet{tasks, append(current.Sessions, s)})) > limit) {
			result = append(result, current)
			current = Packet{Tasks: tasks}
		}
		current.Sessions = append(current.Sessions, s)
	}
	for _, s := range sessions {
		if fits(s) {
			add(s)
			continue
		}
		history := append([]Turn(nil), s.Context...)
		if len(history) > 2 {
			history = history[len(history)-2:]
		}
		for len(s.Evaluate) > 0 {
			part := s
			part.Context = context(history)
			part.Evaluate = s.Evaluate[:1]
			for len(part.Context) > 0 && !fits(part) {
				part.Context = part.Context[1:]
			}
			if !fits(part) {
				return nil, errors.New("single instruction exceeds model budget")
			}
			// Exponential probing avoids encoding the entire remaining history
			// for every small packet; binary refinement finds the maximal fit.
			n, failed := 1, 0
			for n < len(s.Evaluate) {
				probe := min(len(s.Evaluate), n*2)
				trial := part
				trial.Evaluate = s.Evaluate[:probe]
				if !fits(trial) {
					failed = probe
					break
				}
				n = probe
			}
			if failed > n+1 {
				n += sort.Search(failed-n-1, func(i int) bool {
					trial := part
					trial.Evaluate = s.Evaluate[:n+i+1]
					return !fits(trial)
				})
			}
			part.Evaluate = s.Evaluate[:n]
			add(part)
			for _, t := range part.Evaluate {
				t.ID = "H" + t.ID
				history = append(history, t)
			}
			if len(history) > 2 {
				history = history[len(history)-2:]
			}
			s.Evaluate = s.Evaluate[n:]
		}
	}
	if len(current.Sessions) > 0 {
		result = append(result, current)
	}
	return result, nil
}
