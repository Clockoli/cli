package ai

import (
	"crypto/sha256"
	"testing"
	"time"
)

func TestGenericOriginRequiresIndependentEvidence(t *testing.T) {
	g := GenericSource{history: map[[32]byte]int{sha256.Sum256([]byte("match")): 1}}
	for _, v := range []struct {
		event  GenericEvent
		origin InputOrigin
	}{
		{GenericEvent{Begin: true, Text: "match"}, DirectInput},
		{GenericEvent{Begin: true, Text: "match", Generated: true}, GeneratedInput},
		{GenericEvent{Begin: true, Text: "other"}, ProbableInput},
		{GenericEvent{Kind: "user_feedback", Text: "match"}, ProbableInput},
		{GenericEvent{Role: "user", Text: "match", Child: true}, ChildInput},
		{GenericEvent{Text: "match", Service: true}, ServiceInput},
		{GenericEvent{}, UnknownInput},
	} {
		v.event.At = time.Unix(1776162400, 0)
		v.event.Facts = map[string]string{}
		rows := []GenericEvent{v.event}
		if g.classify(rows) != nil || rows[0].Facts["human"] != string(v.origin) || rows[0].Capabilities().Attribution {
			t.Fatal(v.origin)
		}
	}
}
