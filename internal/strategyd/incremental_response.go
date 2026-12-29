package strategyd

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

// IncrementalResponseSchema applies only to newly submitted automatic packets.
// Statuses and task lists have distinct JSON types. Membership, range order,
// and overlaps are also checked against the exact packet at runtime.
const IncrementalResponseSchema = `{
  "type":"object","additionalProperties":false,"required":["sessions"],
  "properties":{"sessions":{"type":"array","items":{
    "type":"object","additionalProperties":false,"required":["id","primary","exceptions"],
    "properties":{
      "id":{"type":"string","pattern":"^S[1-9][0-9]*$"},
      "primary":{"anyOf":[{"type":"null"},{"type":"string","pattern":"^T[1-9][0-9]*$"},{"type":"string","enum":["unrelated","unresolved"]}]},
      "exceptions":{"type":"array","items":{
        "type":"object","additionalProperties":false,"required":["first","last","owner"],
        "properties":{
          "first":{"type":"string","pattern":"^Q[1-9][0-9]*$"},
          "last":{"type":"string","pattern":"^Q[1-9][0-9]*$"},
          "owner":{"anyOf":[{"type":"string","enum":["unrelated","unresolved"]},{"type":"array","items":{"type":"string","pattern":"^T[1-9][0-9]*$"}}]}
        }
      }}
    }
  }}}
}`

const incrementalResponseFormat = "Exceptions use objects with first, last and owner. Use a nonempty array of task IDs for task ownership, even for one task. Use a standalone string unrelated or unresolved for those outcomes. Never combine a status with a task ID."

func IncrementalPrefix() string {
	legacyFormat := "Exceptions are ordered non-overlapping inclusive ranges [first Q ID,last Q ID,owner] in that session's turn order. Repeat the ID for a single turn. Owner is a task ID, unrelated, unresolved or task IDs joined with + only for genuinely joint work, never alternatives."
	format := "Exceptions are ordered non-overlapping inclusive ranges in that session's turn order. Repeat the ID for a single turn. " + incrementalResponseFormat + " Multiple task IDs mean genuinely joint work, never alternatives."
	return strings.Replace(prompt, legacyFormat, format, 1) + "DATA:\n"
}

func (p Packet) IncrementalRequest() []byte {
	return append([]byte(IncrementalPrefix()), encode(p)...)
}

// TechnicalFailure is a local result, never a legal provider ownership value.
const TechnicalFailure = "technical_failure"

// ValidateIncremental localizes invalid responses to identifiable ranges or
// sessions. Each evaluated turn receives either a verified owner or a local
// technical failure. An unidentifiable session or ambiguous JSON rejects the
// packet. The legacy format is accepted only for replay of a legacy receipt.
func (p Packet) ValidateIncremental(raw []byte, structured bool) (map[string]string, error) {
	var envelope map[string]json.RawMessage
	var rows []json.RawMessage
	if !utf8.Valid(raw) || !attributionprovider.UniqueJSON(raw) || json.Unmarshal(raw, &envelope) != nil ||
		len(envelope) != 1 || json.Unmarshal(envelope["sessions"], &rows) != nil || len(rows) == 0 {
		return nil, invalid
	}
	var tasks map[string]Task
	if json.Unmarshal(p.Tasks, &tasks) != nil {
		return nil, invalid
	}
	sessions := make(map[string]Session, len(p.Sessions))
	for _, session := range p.Sessions {
		sessions[session.ID] = session
	}
	byID := make(map[string][]map[string]json.RawMessage, len(sessions))
	for _, raw := range rows {
		var row map[string]json.RawMessage
		var id string
		if json.Unmarshal(raw, &row) != nil || json.Unmarshal(row["id"], &id) != nil || sessions[id].ID == "" {
			return nil, invalid
		}
		byID[id] = append(byID[id], row)
	}
	result := map[string]string{}
	for _, session := range p.Sessions {
		for _, q := range session.Evaluate {
			result[q.ID] = TechnicalFailure
		}
		if choices := byID[session.ID]; len(choices) == 1 {
			for i, owner := range validateIncrementalSession(session, choices[0], tasks, structured) {
				result[session.Evaluate[i].ID] = owner
			}
		}
	}
	return result, nil
}

func validateIncrementalSession(session Session, row map[string]json.RawMessage, tasks map[string]Task, structured bool) []string {
	var exceptions []json.RawMessage
	if len(row) != 3 || row["primary"] == nil || json.Unmarshal(row["exceptions"], &exceptions) != nil || exceptions == nil {
		return nil
	}
	primary := incrementalOwner(row["primary"], tasks, false, structured)
	index := map[string]int{}
	owners := make([]string, len(session.Evaluate))
	for i, q := range session.Evaluate {
		index[q.ID] = i
		owners[i] = primary
	}
	type exceptionRange struct {
		first, last int
		owner       string
	}
	ranges := make([]exceptionRange, 0, len(exceptions))
	for _, raw := range exceptions {
		first, last, owner := incrementalException(raw, structured)
		lo, a := index[first]
		hi, b := index[last]
		if !a || !b || lo > hi {
			return nil // No safe affected range or primary fallback can be inferred.
		}
		ranges = append(ranges, exceptionRange{lo, hi, incrementalOwner(owner, tasks, true, structured)})
	}
	// Detect out-of-order ranges and overlaps by tracking the furthest prior
	// end and earliest following start. Quarantine both conflicting ranges
	// in full. No ambiguous override can fall back to the session primary.
	following := make([]int, len(ranges))
	next := len(owners)
	for i := len(ranges) - 1; i >= 0; i-- {
		following[i] = next
		next = min(next, ranges[i].first)
	}
	// Sweep the ranges via starts/ends so overlapping invalid ranges don't
	// cause quadratic expansion. Only ordered, isolated ranges carry owners.
	blocked := make([]int, len(owners)+1)
	previous := -1
	for i, r := range ranges {
		if r.first <= previous || r.last >= following[i] || r.owner == TechnicalFailure {
			blocked[r.first]++
			blocked[r.last+1]--
		} else {
			for j := r.first; j <= r.last; j++ {
				owners[j] = r.owner
			}
		}
		previous = max(previous, r.last)
	}
	depth := 0
	for i := range owners {
		depth += blocked[i]
		if depth != 0 {
			owners[i] = TechnicalFailure
		}
	}
	return owners
}

func incrementalException(raw json.RawMessage, structured bool) (first, last string, owner json.RawMessage) {
	if structured {
		var rangeFields map[string]json.RawMessage
		if json.Unmarshal(raw, &rangeFields) != nil {
			return "", "", nil
		}
		if json.Unmarshal(rangeFields["first"], &first) != nil || json.Unmarshal(rangeFields["last"], &last) != nil {
			return "", "", nil
		}
		if len(rangeFields) == 3 {
			owner = rangeFields["owner"]
		}
		return first, last, owner
	}
	var parts []json.RawMessage
	if json.Unmarshal(raw, &parts) != nil || len(parts) < 2 ||
		json.Unmarshal(parts[0], &first) != nil || json.Unmarshal(parts[1], &last) != nil {
		return "", "", nil
	}
	if len(parts) == 3 {
		owner = parts[2]
	}
	return first, last, owner
}

func incrementalOwner(raw json.RawMessage, tasks map[string]Task, exception, structured bool) string {
	var label string
	var ids []string
	if raw == nil || bytes.Equal(raw, []byte("null")) {
		return TechnicalFailure
	}
	if json.Unmarshal(raw, &label) == nil {
		if label == "unrelated" || label == "unresolved" {
			return label
		}
		if exception && structured {
			return TechnicalFailure
		}
		ids = []string{label}
		if exception {
			ids = strings.Split(label, "+")
		}
	} else if !exception || !structured || json.Unmarshal(raw, &ids) != nil || len(ids) == 0 {
		return TechnicalFailure
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if _, ok := tasks[id]; !ok || seen[id] {
			return TechnicalFailure
		}
		seen[id] = true
	}
	return strings.Join(ids, "+")
}
