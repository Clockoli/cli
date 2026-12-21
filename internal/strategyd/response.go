package strategyd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

var invalid = errors.New("invalid session classification")

// Validate expands inclusive ranges in session order, never by global Q number.
func (p Packet) Validate(raw []byte) (map[string]string, error) {
	var envelope map[string]json.RawMessage
	var rows []map[string]json.RawMessage
	if !utf8.Valid(raw) || !attributionprovider.UniqueJSON(raw) || json.Unmarshal(raw, &envelope) != nil || len(envelope) != 1 || json.Unmarshal(envelope["sessions"], &rows) != nil || len(rows) != len(p.Sessions) || len(rows) == 0 {
		return nil, invalid
	}
	var tasks map[string]Task
	if json.Unmarshal(p.Tasks, &tasks) != nil {
		return nil, invalid
	}
	valid := func(owner string, joint bool) bool {
		if owner == "unrelated" || owner == "unresolved" {
			return true
		}
		ids := strings.Split(owner, "+")
		if !joint && len(ids) > 1 {
			return false
		}
		seen := map[string]bool{}
		for _, k := range ids {
			if _, ok := tasks[k]; !ok || seen[k] {
				return false
			}
			seen[k] = true
		}
		return true
	}
	expected := map[string]Session{}
	for _, s := range p.Sessions {
		expected[s.ID] = s
	}
	result := map[string]string{}
	for _, row := range rows {
		var id string
		var primary *string
		var exceptions [][]string
		if len(row) != 3 || json.Unmarshal(row["id"], &id) != nil || json.Unmarshal(row["primary"], &primary) != nil || json.Unmarshal(row["exceptions"], &exceptions) != nil || exceptions == nil || primary != nil && !valid(*primary, false) {
			return nil, invalid
		}
		s, ok := expected[id]
		if !ok {
			return nil, invalid
		}
		delete(expected, id)
		index := map[string]int{}
		for j, t := range s.Evaluate {
			index[t.ID] = j
			if primary != nil {
				result[t.ID] = *primary
			}
		}
		cursor := 0
		for _, x := range exceptions {
			if len(x) != 3 || !valid(x[2], true) {
				return nil, invalid
			}
			first, a := index[x[0]]
			last, b := index[x[1]]
			if !a || !b || first < cursor || last < first || primary == nil && first != cursor {
				return nil, invalid
			}
			for _, t := range s.Evaluate[first : last+1] {
				result[t.ID] = x[2]
			}
			cursor = last + 1
		}
		if primary == nil && cursor != len(s.Evaluate) {
			return nil, fmt.Errorf("%w: uncovered turns", invalid)
		}
	}
	return result, nil
}

// SameLayout is only for explicitly labelled downstream accounting replay.
// Compare all structure and context, permitting just evaluated text changes.
func (p Packet) SameLayout(prior []byte) bool {
	data, ok := bytes.CutPrefix(prior, []byte(Prefix()))
	if !ok || !attributionprovider.UniqueJSON(data) {
		return false
	}
	var old, current map[string]any
	if json.Unmarshal(data, &old) != nil || json.Unmarshal(encode(p), &current) != nil {
		return false
	}
	for _, m := range []map[string]any{old, current} {
		sessions, _ := m["sessions"].([]any)
		for _, v := range sessions {
			s, _ := v.(map[string]any)
			turns, _ := s["evaluate"].([]any)
			for _, t := range turns {
				fields, _ := t.([]any)
				if len(fields) != 3 {
					return false
				}
				if _, ok := fields[2].(string); !ok {
					return false
				}
				fields[2] = ""
			}
		}
	}
	return reflect.DeepEqual(old, current)
}
