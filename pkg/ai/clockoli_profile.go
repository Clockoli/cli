package ai

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type genericProfile struct {
	Parser  Parser
	Sources []sourceRule
}
type field string // fixed key chains, with ordered aliases separated by |
type unit uint8

const (
	iso unit = iota
	seconds
	millis
)

type clock struct {
	Key  field
	Unit unit
}
type sourceRule struct {
	Children                  string
	Parent, Summary           field
	File, Table, Header       string
	Folder, Container         bool
	Session, Role, Kind, Lead field
	Clock                     clock
	Rules                     []eventRule
}
type eventRule struct {
	BlockText                                      field
	When, Role                                     string
	ID, Model, Text                                field
	Begin, End, Interrupt, FirstOnly, QueryWrapper bool
	Usage                                          counterRule
}
type countMode uint8

const (
	noCount countMode = iota
	step
	replacement
	snapshot
)

type layout uint8

const (
	unknownLayout layout = iota
	inclusive
	separate
)

type counterRule struct {
	Mode                                                  countMode
	Root, Input, Output, Read, Write, Reason, Total       field
	Layout                                                layout
	Embedded, Actual, OptionalCache, OutputExcludesReason bool
}

// GenericEvent stays in process. A candidate is NOT permission to submit a message.
type GenericEvent struct {
	Parent                                                        string
	Generated, Service, Hidden                                    bool
	Channel                                                       string
	Agent, Path, Table, Row, Session, ID, Kind, Role, Model, Text string
	Position                                                      int64
	At                                                            time.Time
	Start, End                                                    time.Time
	Begin, Finish, Interrupted, Child, SessionTotal, Invalid      bool
	Usage                                                         *LocalActivityUsage
	Total                                                         *int64
	Counter                                                       string
	Facts                                                         map[string]string
}

func (GenericEvent) MarshalJSON() ([]byte, error) {
	return nil, errors.New("private local observation")
}

type profileObserver struct {
	profile genericProfile
	events  []GenericEvent
	header  map[string]string
}

func (f field) get(obj map[string]any) any {
	if f == "" {
		return nil
	}
	for _, p := range strings.Split(string(f), "|") {
		var v any = obj
		for _, part := range strings.Split(p, ".") {
			m, _ := v.(map[string]any)
			v = m[part]
		}
		if v != nil {
			return v
		}
	}
	return nil
}
func (f field) str(m map[string]any) string { v, _ := f.get(m).(string); return strings.TrimSpace(v) }
func (c clock) read(m map[string]any) time.Time {
	v := c.Key.get(m)
	if s, ok := v.(string); ok {
		if stamp, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return stamp.UTC()
		}
	}
	if c.Unit == iso {
		return time.Time{}
	}
	n, ok := v.(float64)
	if i, yes := v.(int64); yes {
		n, ok = float64(i), true
	}
	if !ok || n <= 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return time.Time{}
	}
	if c.Unit == seconds {
		n *= 1000
	}
	if n < 1e11 || n > 1e14 {
		return time.Time{}
	}
	return time.UnixMilli(int64(math.Round(n))).UTC()
}
func countValue(v any, actual bool) (*int64, bool) {
	if v == nil {
		return nil, true
	}
	if actual {
		obj, ok := v.(map[string]any)
		if !ok || len(obj) != 1 {
			return nil, false
		}
		v = field("actual|Actual").get(obj)
		if v == nil {
			return nil, false
		}
	}
	var n int64
	switch x := v.(type) {
	case int64:
		n = x
	case int:
		n = int64(x)
	case float64:
		if x > 1<<53-1 || x != math.Trunc(x) {
			return nil, false
		}
		n = int64(x)
	default:
		return nil, false
	}
	if n < 0 {
		return nil, false
	}
	return &n, true
}
func addCounts(parts ...*int64) *int64 {
	var total int64
	for _, n := range parts {
		if n == nil || *n < 0 || math.MaxInt64-total < *n {
			return nil
		}
		total += *n
	}
	return &total
}
func (c counterRule) read(e *GenericEvent, m map[string]any) {
	if c.Mode == noCount {
		return
	}
	var raw any = m
	if c.Root != "" {
		raw = c.Root.get(m)
	}
	if raw == nil {
		return
	}
	e.Counter = "unverified"
	if c.Embedded {
		if s, ok := raw.(string); ok {
			if len(s) > 1<<20 || json.Unmarshal([]byte(s), &raw) != nil {
				e.Invalid = true
				return
			}
		}
	}
	obj, ok := raw.(map[string]any)
	if !ok || obj["usageMissing"] == true || obj["cancelReason"] != nil || obj["streamingFailedMessage"] != nil {
		e.Invalid = true
		return
	}
	get := func(k field) *int64 {
		n, ok := countValue(k.get(obj), c.Actual)
		if !ok {
			e.Invalid = true
		}
		return n
	}
	u := &LocalActivityUsage{Input: get(c.Input), Output: get(c.Output), CachedInput: get(c.Read), CacheWrite: get(c.Write), Reasoning: get(c.Reason), Semantics: "delta"}
	nativeTotal := get(c.Total)
	if u.Input == nil && u.Output == nil && u.CachedInput == nil && u.CacheWrite == nil && u.Reasoning == nil {
		return
	}
	if c.OptionalCache {
		if _, ok := obj[string(c.Read)]; !ok && u.CachedInput == nil {
			u.CachedInput = new(int64)
		}
		if _, ok := obj[string(c.Write)]; !ok && u.CacheWrite == nil {
			u.CacheWrite = new(int64)
		}
	}
	e.Counter = "step"
	if c.Mode == snapshot {
		e.SessionTotal = true
		e.Counter = "session"
		u.Semantics = "cumulative"
	}
	if c.Mode == replacement {
		e.Counter = "request-image"
	}
	if e.Invalid {
		return
	}
	e.Usage = u
	in, out := u.Input, u.Output
	if c.Layout == separate {
		in = addCounts(in, u.CachedInput, u.CacheWrite)
	}
	if c.Layout == inclusive && in != nil {
		var fields []*int64
		for _, v := range []*int64{u.CachedInput, u.CacheWrite} {
			if v != nil {
				fields = append(fields, v)
			}
		}
		if sum := addCounts(fields...); sum == nil || *sum > *in {
			e.Invalid = true
			return
		}
	}
	if c.Layout == unknownLayout {
		return
	}
	if c.OutputExcludesReason {
		out = addCounts(out, u.Reasoning)
	} else if u.Reasoning != nil && out != nil && *u.Reasoning > *out {
		e.Invalid = true
		return
	}
	total := addCounts(in, out)
	if nativeTotal != nil && (total == nil || *total != *nativeTotal) {
		e.Invalid = true
		return
	}
	e.Total = total
	e.Facts["usage"] = "native"
	e.Facts["layout"] = map[layout]string{inclusive: "inclusive", separate: "separate"}[c.Layout]
	if total != nil {
		e.Facts["total"] = "derived"
	}
}
func (s sourceRule) accepts(path, table string) bool {
	if s.Table != "" {
		return s.Table == table
	}
	return table == "" && s.File != "" && (filepath.Base(path) == s.File || strings.HasPrefix(s.File, ".") && strings.HasSuffix(path, s.File))
}
func profileText(v any, wrapper bool) string {
	if arr, ok := v.([]any); ok {
		for _, v := range arr {
			if part, ok := v.(map[string]any); ok && (part["type"] == "tool_result" || part["tool_use_id"] != nil) {
				return ""
			}
		}
	}
	text := profileContent(v)
	if wrapper && strings.HasPrefix(text, "<user_query>") && strings.HasSuffix(text, "</user_query>") {
		text = profileContent(strings.TrimSuffix(strings.TrimPrefix(text, "<user_query>"), "</user_query>"))
	}
	return text
}
func (o *profileObserver) observe(path, table, row string, pos int64, m, parent map[string]any) {
	for _, s := range o.profile.Sources {
		if !s.accepts(path, table) || table == "" && s.Container != (parent != nil) {
			continue
		}
		kind, role := s.Kind.str(m), s.Role.str(m)
		for _, r := range s.Rules {
			if r.When != "" && r.When != kind || r.Role != "" && r.Role != role || r.FirstOnly && pos != 0 {
				continue
			}
			service := profileBlocked(m) || profileBlocked(profileObject(m["message"])) || profileBlocked(profileObject(m["payload"])) || profileBlocked(profileObject(field("message.payload").get(m))) || m["partial"] == true
			generated := m["synthetic"] == true || m["isSynthetic"] == true || m["background"] == true
			e := GenericEvent{Agent: o.profile.Parser.Name(), Path: path, Table: table, Row: row, Position: pos, Kind: kind, Role: role, At: s.Clock.read(m), ID: r.ID.str(m), Model: r.Model.str(m), Begin: r.Begin, Finish: r.End, Interrupted: r.Interrupt, Facts: map[string]string{"agent": "derived", "position": "derived"}}
			e.Service = service
			e.Generated = generated
			e.Channel = field("channel").str(m)
			e.Session = s.Session.str(m)
			e.Parent = s.Parent.str(m)
			if v := s.Summary.get(m); v != nil && v != false && v != int64(0) && v != float64(0) {
				return
			}
			if s.Container {
				owner := s.Session.str(parent)
				if s.Children != "" {
					e.Session = ""
				}
				if owner != "" && e.Session != "" && owner != e.Session {
					e.Invalid = true
				}
				if owner != "" {
					e.Session = owner
					e.Facts["session"] = "container"
				}
				if s.Lead != "" && s.Lead.str(parent) != "lead" {
					e.Child = true
				}
			}
			if s.Folder {
				e.Session = filepath.Base(filepath.Dir(path))
				e.Facts["session"] = "directory"
			}
			if s.Header != "" {
				if kind == s.Header {
					o.header[path] = e.ID
				}
				if sid := o.header[path]; sid != "" {
					if e.Session != "" && e.Session != sid {
						e.Invalid = true
					}
					if e.Session == "" {
						e.Session = sid
						e.Facts["session"] = "header"
					}
				}
			}
			if e.Session != "" && e.Facts["session"] == "" {
				e.Facts["session"] = "native"
			}
			if e.ID != "" {
				e.Facts["id"] = "native"
			}
			if !e.At.IsZero() {
				e.Facts["time"] = "native"
			}
			if e.Model != "" {
				e.Facts["model"] = "native"
			}
			if !e.Service && !e.Child && !e.Invalid {
				v := r.Text.get(m)
				if r.BlockText != "" {
					blocks, ok := genericAIDecodedValue(v).([]any)
					if !ok {
						e.Invalid = true
					}
					var texts []any
					for _, block := range blocks {
						part := profileObject(block)
						if part["type"] == "tool_result" || part["type"] == "sub_agent_report" || part["type"] == "shell_command" {
							e.Service = true
						}
						if profileObject(part["data"])["hidden"] == true {
							e.Hidden = true
							e.Generated = true
						}
						if part["type"] == "text" && !profileBlocked(part) {
							if text, ok := r.BlockText.get(part).(string); ok {
								texts = append(texts, text)
							}
						}
					}
					v = texts
				}
				e.Text = profileText(v, r.QueryWrapper)
			}
			if e.Generated || e.Service {
				e.Text = ""
			}
			if e.Text != "" {
				e.Facts["text"] = "native"
				e.Facts["human"] = "ambiguous"
			}
			if !e.Invalid && !e.Service {
				r.Usage.read(&e, m)
			}
			o.events = append(o.events, e)
			return
		}
	}
}

// Complete only explicit start/end pairs in source order. A steering message
// or a second open boundary makes ownership ambiguous until the next end.
func (o *profileObserver) finish() ([]GenericEvent, error) {
	active := map[string]int{}
	blocked := map[string]bool{}
	seen := map[[4]string]GenericEvent{}
	var result []GenericEvent
	parents := map[string]string{}
	for _, e := range o.events {
		if e.Parent != "" && e.Session != "" {
			if old := parents[e.Session]; old != "" && old != e.Parent {
				return nil, errGenericObservation
			}
			parents[e.Session] = e.Parent
		}
	}
	for _, e := range o.events {
		if parent := parents[e.Session]; parent != "" {
			e.Child = true
			e.Text = ""
			delete(e.Facts, "text")
			delete(e.Facts, "human")
			e.Parent = parent
			e.Facts["parent"] = "session"
		}
		if e.ID != "" && e.Session != "" {
			k := [4]string{e.Session, e.Kind, e.Table, e.ID}
			if old, ok := seen[k]; ok {
				old.Row, old.Path, old.Position = e.Row, e.Path, e.Position
				if !reflect.DeepEqual(old, e) {
					return nil, errGenericObservation
				}
				continue
			}
			seen[k] = e
		}
		key := e.Path + "\x00" + e.Session
		n, open := active[key]
		if e.Begin {
			if open {
				blocked[key] = true
			}
			active[key] = len(result)
		}
		if e.Interrupted {
			blocked[key] = true
		}
		if e.Finish {
			if open && !blocked[key] && !e.At.IsZero() && !result[n].At.IsZero() && e.At.After(result[n].At) {
				result[n].Start, result[n].End = result[n].At, e.At
				result[n].Facts["duration"] = "derived"
			}
			delete(active, key)
			delete(blocked, key)
		}
		result = append(result, e)
	}
	return result, nil
}

func (e GenericEvent) Coordinate() string {
	return e.Table + "\x00" + e.Row + "\x00" + strconv.FormatInt(e.Position, 10)
}

// Per observation, never a global production allow-list. Direct input and
// admission require separate origin and privacy proofs at the call site.
type GenericCapabilities struct {
	Activity, Session, Human, Request, Tokens, Model, Timing, Attribution bool
}

func (e GenericEvent) Capabilities() GenericCapabilities {
	var c GenericCapabilities
	c.Activity = !e.At.IsZero() || e.Text != "" || e.Model != "" || e.Usage != nil
	c.Session = e.Session != "" && !e.Invalid
	c.Human = e.Text != "" && (e.Facts["human"] == "corroborated") && !e.Child && !e.Invalid
	c.Request = e.Text != "" && e.ID != "" && c.Session
	c.Tokens = e.Usage != nil && !e.Invalid
	c.Model = e.Model != ""
	c.Timing = !e.Start.IsZero() && e.End.After(e.Start)
	c.Attribution = c.Human && c.Session && e.Facts["admission"] == "verified"
	return c
}

func profileObject(v any) map[string]any { m, _ := genericAIDecodedValue(v).(map[string]any); return m }

// Only look in an explicitly typed envelope. Recursive search would treat
// historical conversations, tool results and API titles as fresh input.
func profileBlocked(m map[string]any) bool {
	for _, k := range []string{"synthetic", "background", "isSynthetic", "is_meta", "isMeta", "ignored", "tool_call_id", "tool_use_id", "isSidechain"} {
		if v := m[k]; v != nil && v != false && v != float64(0) && v != int64(0) {
			return true
		}
	}
	for _, k := range []string{"role", "type"} {
		switch genericAIKey(genericAIString(m[k])) {
		case "tool", "toolresult", "tooloutput", "function", "system", "developer", "attachment", "image", "thinking", "reasoning":
			return true
		}
	}
	return false
}

var unsafeEnvelope = regexp.MustCompile("(?i)<[/]?(system-reminder|environment_context|tool[-_]result|attachment|image|local-command-stdout|local-command-stderr)\\b")

func profileContent(v any) string {
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	var parts []string
	for _, item := range list {
		if obj, ok := item.(map[string]any); ok {
			if profileBlocked(obj) || obj["role"] != nil || (obj["type"] != "text" && obj["type"] != "input_text") {
				continue
			}
			item = obj["text"]
		}
		if s, ok := item.(string); ok {
			s = strings.TrimSpace(s)
			if s != "" && !syntheticHermesUser(s) && !unsafeEnvelope.MatchString(s) {
				parts = append(parts, s)
			}
		}
	}
	return strings.Join(parts, "\n")
}
