package ai

import (
	"encoding/json"

	"reflect"
	"testing"
)

// Numbers in this table are hand-labelled per physical observation.
// Each new image supersedes the previous one. A smaller image is neither
// negative consumption nor evidence of new billable events after a reset.
func TestProfileResourceImages(t *testing.T) {
	type sample struct {
		raw                         string
		in, read, write, out, total int64
	}
	fixtures := []struct {
		p           Parser
		row, rule   int
		first, next sample
	}{
		{Kimi{}, 0, 3,
			sample{`{"message":{"payload":{"token_usage":{"input_other":50,"input_cache_read":7,"input_cache_creation":4,"output":10}}}}`, 50, 7, 4, 10, 71},
			sample{`{"message":{"payload":{"token_usage":{"input_other":2,"output":3}}}}`, 2, 0, 0, 3, 5}},
		{Droid{}, 0, 2,
			sample{`{"message":{"usage":{"input_tokens":21,"output_tokens":9,"cache_read_input_tokens":4,"cache_creation_input_tokens":1}}}`, 21, 4, 1, 9, 35},
			sample{`{"message":{"usage":{"input_tokens":3,"output_tokens":1}}}`, 3, -1, -1, 1, -1}},
		{KiloCode{}, 0, 2,
			sample{`{"text":"{\"tokensIn\":9,\"tokensOut\":5,\"cacheWrites\":2,\"cacheReads\":6}"}`, 9, 6, 2, 5, 14},
			sample{`{"text":"{\"tokensIn\":3,\"tokensOut\":0}"}`, 3, -1, -1, 0, 3}},
		{ClineCLI{}, 0, 1,
			sample{`{"metrics":{"inputTokens":45,"cacheReadTokens":30,"cacheWriteTokens":5,"outputTokens":8}}`, 45, 30, 5, 8, -1},
			sample{`{"metrics":{"inputTokens":3,"cacheReadTokens":0,"cacheWriteTokens":0,"outputTokens":2}}`, 3, 0, 0, 2, -1}},
		{Forge{}, 0, 1,
			sample{`{"usage":{"prompt_tokens":{"Actual":31},"cached_tokens":{"actual":20},"completion_tokens":{"actual":9},"total_tokens":{"actual":40}}}`, 31, 20, -1, 9, 40},
			sample{`{"usage":{"prompt_tokens":{"actual":5},"completion_tokens":{"actual":1}}}`, 5, -1, -1, 1, 6}},
		{MistralVibe{}, 1, 0,
			sample{`{"stats":{"session_prompt_tokens":32,"session_cached_tokens":20,"session_completion_tokens":9}}`, 32, 20, -1, 9, 41},
			sample{`{"stats":{"session_prompt_tokens":8,"session_cached_tokens":2,"session_completion_tokens":3}}`, 8, 2, -1, 3, 11}},
		{OMP{}, 0, 2,
			sample{`{"message":{"usage":{"input":12,"cacheRead":4,"cacheWrite":2,"output":6,"totalTokens":24}}}`, 12, 4, 2, 6, 24},
			sample{`{"message":{"usage":{"input":3,"cacheRead":1,"cacheWrite":0,"output":1,"totalTokens":5}}}`, 3, 1, 0, 1, 5}},
	}
	opt := func(v int64) *int64 {
		if v < 0 {
			return nil
		}
		return &v
	}
	for _, f := range fixtures {
		t.Run(f.p.Name(), func(t *testing.T) {
			var rule counterRule
			for _, profile := range genericProfiles {
				if profile.Parser.Name() == f.p.Name() {
					rule = profile.Sources[f.row].Rules[f.rule].Usage
				}
			}
			var previous GenericEvent
			for i, tc := range []sample{f.first, f.first, f.next} {
				var m map[string]any
				if err := json.Unmarshal([]byte(tc.raw), &m); err != nil {
					t.Fatal(err)
				}
				e := GenericEvent{Facts: map[string]string{}}
				rule.read(&e, m)
				expectUsage(t, e, opt(tc.in), opt(tc.read), opt(tc.write), opt(tc.out), opt(tc.total))
				if i == 1 && !reflect.DeepEqual(previous, e) {
					t.Fatal("unstable replacement")
				}
				previous = e
			}
		})
	}
}
func TestProfileCounterConflicts(t *testing.T) {
	for _, f := range []struct {
		parser Parser
		rule   int
		body   string
	}{
		{Forge{}, 1, `{"usage":{"prompt_tokens":{"Approx":30},"completion_tokens":{"Actual":4}}}`},
		{OMP{}, 2, `{"message":{"usage":{"input":1,"output":2,"cacheRead":3,"cacheWrite":4,"totalTokens":9}}}`},
		{Kimi{}, 3, `{"message":{"payload":{"token_usage":{"input_other":1,"output":-7}}}}`},
	} {
		var raw map[string]any
		if err := json.Unmarshal([]byte(f.body), &raw); err != nil {
			t.Fatal(err)
		}
		e := GenericEvent{Facts: map[string]string{}}
		for _, p := range genericProfiles {
			if p.Parser.Name() == f.parser.Name() {
				p.Sources[0].Rules[f.rule].Usage.read(&e, raw)
			}
		}
		if !e.Invalid || e.Capabilities().Tokens || e.Total != nil {
			t.Fatal("accepted conflicting or estimated usage")
		}
	}
}

func expectUsage(t *testing.T, e GenericEvent, in, read, write, out, total *int64) {
	t.Helper()
	u := e.Usage
	if e.Invalid || u == nil || !reflect.DeepEqual([]*int64{u.Input, u.CachedInput, u.CacheWrite, u.Output, e.Total}, []*int64{in, read, write, out, total}) || u.Reasoning != nil {
		t.Fatalf("unexpected accounting, invalid=%v usage=%v", e.Invalid, u != nil)
	}
}
func TestExplicitProfileRegistration(t *testing.T) {
	n := 0
	for _, s := range GenericProviders() {
		_, e := selectedProfile(s.Name)
		if (e == nil) != s.Selectable {
			t.Fatal(s.Name)
		}
		if s.Selectable {
			n++
		}
	}
	if n != 3 {
		t.Fatal("unexpected registration")
	}
	for _, s := range []string{"codex", "opencode", "hermes", "claude", "", "all", "zcode", "typo"} {
		if _, e := selectedProfile(s); e == nil {
			t.Fatal("unreviewed provider")
		}
	}
}
