// Package activitysegment groups native event evidence without inferring missing
// turn boundaries, human provenance, or elapsed working time.
package activitysegment

import "time"

type Event struct {
	SourceID  string    `json:"-"`
	SessionID string    `json:"-"`
	ID        string    `json:"-"` // Native byte offset or row ID, preserved verbatim.
	Kind      string    `json:"kind"`
	Role      string    `json:"role"`
	TurnID    string    `json:"-"`
	At        time.Time `json:"-"`
	Status    string    `json:"status"` // complete, aborted, incomplete, conflict, unresolved.
}

// Codex consumes events in native source order. Pass the complete retained
// event prefix on restart; a suffix alone cannot establish an active turn.
// A start and end are both required for a complete segment. No duration is
// inferred from adjacent user or assistant messages.
func Codex(input []Event) []Event {
	out := append([]Event(nil), input...)
	type turn struct {
		id       string
		indices  []int
		conflict bool
	}
	type state struct {
		active  *turn
		turns   []*turn
		closed  map[string]*turn
		unknown bool
	}
	states := map[string]*state{}
	for i := range out {
		e := &out[i]
		key := e.SourceID + "\x00" + e.SessionID
		s := states[key]
		if s == nil {
			s = &state{}
			states[key] = s
		}
		switch e.Kind {
		case "task_started":
			if e.TurnID == "" {
				e.Status = "unresolved"
				continue
			}
			if s.active != nil {
				s.active.conflict = true
				s.unknown = true
				e.Status = "conflict"
				s.active = nil
				continue
			}
			if s.unknown || s.closed[e.TurnID] != nil {
				if prior := s.closed[e.TurnID]; prior != nil {
					prior.conflict = true
				}
				s.unknown = true
				e.Status = "conflict"
				continue
			}
			tr := &turn{id: e.TurnID, indices: []int{i}}
			s.active = tr
			s.turns = append(s.turns, tr)
		case "task_complete", "turn_aborted":
			if previous := s.closed[e.TurnID]; previous != nil {
				previous.conflict = true
			}
			if e.TurnID == "" || s.active == nil || s.active.id != e.TurnID || s.unknown {
				e.Status = "conflict"
				s.unknown = true
				if s.active != nil {
					s.active.conflict = true
					s.active = nil
				}
				continue
			}
			tr := s.active
			tr.indices = append(tr.indices, i)
			status := "complete"
			if e.Kind == "turn_aborted" {
				status = "aborted"
			}
			for _, index := range tr.indices {
				out[index].Status = status
			}
			s.active = nil
			if s.closed == nil {
				s.closed = make(map[string]*turn)
			}
			s.closed[tr.id] = tr
		default:
			if s.unknown {
				e.Status = "conflict"
			} else if s.active != nil {
				e.TurnID = s.active.id
				s.active.indices = append(s.active.indices, i)
			} else {
				e.Status = "unresolved"
			}
		}
	}
	for _, s := range states {
		for _, tr := range s.turns {
			if tr.conflict {
				for _, i := range tr.indices {
					out[i].Status = "conflict"
					if out[i].Kind == "message" {
						out[i].TurnID = ""
					}
				}
			} else {
				for _, i := range tr.indices {
					if out[i].Status == "" {
						out[i].Status = "incomplete"
					}
				}
			}
		}
	}
	return out
}

type HermesMessage struct {
	SourceID         string `json:"-"`
	ID               string `json:"-"`
	SessionID        string `json:"-"`
	ParentSessionID  string `json:"-"`
	Role             string `json:"role"`
	MessageUID       string `json:"-"`
	Provenance       string `json:"provenance"` // direct (root), continuation_direct, delegated, compression, relay, notification; empty = unknown.
	Classification   string `json:"classification"`
	IndependentHuman bool   `json:"independentHuman"`
}

// Hermes preserves every physical row. Only an explicitly direct user row in
// a root session can be an independent request. UID copies are deduplicated
// within a known continuation lineage, not globally across unrelated roots.
func Hermes(input []HermesMessage) []HermesMessage {
	out := append([]HermesMessage(nil), input...)
	parents := map[string]string{}
	for _, e := range out {
		if e.ParentSessionID != "" {
			parents[e.SessionID] = e.ParentSessionID
		}
	}
	root := func(s string) string {
		seen := map[string]bool{}
		for parents[s] != "" && !seen[s] {
			seen[s] = true
			s = parents[s]
		}
		if seen[s] {
			return ""
		}
		return s
	}
	seenUID := map[string]bool{}
	for i := range out {
		e := &out[i]
		r := root(e.SessionID)
		if e.MessageUID != "" && r != "" {
			key := e.SourceID + "\x00" + r + "\x00" + e.MessageUID
			if seenUID[key] {
				e.Classification = "copy"
				continue
			}
		}
		switch {
		case e.Role != "user":
			e.Classification = "non_user"
		case e.Provenance == "compression":
			e.Classification = "compression"
		case e.Provenance == "relay":
			e.Classification = "relay"
		case e.Provenance == "notification":
			e.Classification = "notification"
		case e.Provenance == "delegated":
			e.Classification = "delegated"
		case parents[e.SessionID] != "" && e.Provenance != "continuation_direct":
			e.Classification = "unresolved"
		case (e.Provenance == "direct" && parents[e.SessionID] == "" || e.Provenance == "continuation_direct" && parents[e.SessionID] != "") && r != "":
			e.Classification = "direct"
			e.IndependentHuman = true
		default:
			e.Classification = "unresolved"
		}
		if e.IndependentHuman && e.MessageUID != "" && r != "" {
			seenUID[e.SourceID+"\x00"+r+"\x00"+e.MessageUID] = true
		}
	}
	return out
}

// GenericInput requires an independently corroborated channel on a root
// session. Only a sealed wire turn or a standalone UI instruction is ready.
func GenericInput(origin, parent string, wire, closed bool) bool {
	return origin == "corroborated" && parent == "" && (!wire || closed)
}
