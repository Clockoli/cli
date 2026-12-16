package ai

import (
	"context"
	"reflect"
	"slices"
	"testing"
)

// Compare the unobserved decoder and its heartbeat projection with the
// original direct call on dated records, preserving order and categories.
func TestClockoliHeartbeatCompatibility(t *testing.T) {
	for _, parser := range []Parser{Kimi{}, KiloCode{}, Crush{}} {
		p := genericAIProvider{parser: parser}
		values := []any{map[string]any{"timestamp": 1776162400.0, "role": "user", "content": "review"}, map[string]any{"timestamp": 1776162403.0, "role": "assistant", "usage": map[string]any{"input_tokens": 10.0, "output_tokens": 5.0}}}
		var original []genericAIEvent
		for _, v := range values {
			original = append(original, genericAIEventFromValue(v))
		}
		ctx := context.Background()
		want, e := genericAIHeartbeatsFromEvents(ctx, p, "sample", slices.Values(original), &genericAIParseState{})
		got, err := genericAIHeartbeatsFromValues(ctx, p, "sample", slices.Values(values))
		if e != nil || err != nil || len(want) == 0 || !reflect.DeepEqual(want, got) {
			t.Fatal("heartbeat mismatch", parser.Name())
		}
		n := 0
		o := genericObservation{accept: func(_ string, m map[string]any) error { n++; return nil }}
		if !reflect.DeepEqual(slices.Collect(genericAIEvents("sample", slices.Values(values), &o)), original) || n != len(values) || o.err != nil {
			t.Fatal("observation changed decoder")
		}
	}
}
