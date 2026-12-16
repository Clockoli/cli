package ai

import (
	"context"
	"errors"
)

// A private context key selects a single authorized read in place of
// discovery. There is no observer in a WakaTime sync or a normal parse.
type genericObservationKey struct{}

var errGenericObservation = errors.New("generic observation incomplete")

type genericObservation struct {
	scan   func(context.Context, genericAIProvider) error
	accept func(string, map[string]any) error
	table  string
	err    error
}

// Observe before the heartbeat path infers times and token counts. The
// callback is local to this scan and may neither mutate nor export its input.
func (o *genericObservation) decode(value any) genericAIEvent {
	event := genericAIEventFromValue(value)
	if o != nil && o.err == nil {
		m, ok := value.(map[string]any)
		if !ok || o.accept == nil {
			o.err = errGenericObservation
		} else {
			o.err = o.accept(o.table, m)
		}
	}
	return event
}
