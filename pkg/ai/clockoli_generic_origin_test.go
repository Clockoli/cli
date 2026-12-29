package ai

import (
	"crypto/sha256"
	"testing"
	"time"
)

func TestGenericOriginRequiresIndependentEvidence(t *testing.T) {
	g := GenericSource{provider: "kimi", history: map[[32]byte]int{sha256.Sum256([]byte("match")): 1}}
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

func TestHistoryCannotIdentifyOccurrences(t *testing.T) {
	for _, body := range []string{"Continue.", "Yes.", "Fix it.", "Run tests.", "Try again.", "Продолжай.", "Да.", "Исправь.", "[Imported context from file test]"} {
		hash := sha256.Sum256([]byte(body))
		for _, count := range []int{0, 1, 2} {
			src := GenericSource{provider: "kimi", history: map[[32]byte]int{hash: count}}
			rows := []GenericEvent{{Begin: true, At: time.Unix(20, 0), Session: "resumed", Text: body, Facts: map[string]string{}}, {Begin: true, At: time.Unix(30, 0), Session: "child", Text: body, Generated: true, Facts: map[string]string{}}}
			if src.classify(rows) != nil || rows[0].Capabilities().Human != (count == 1 && body[0] != '[') || rows[1].Capabilities().Human || rows[1].Text != "" || rows[0].Capabilities().Attribution {
				t.Fatal("history promoted an ambiguous turn")
			}
		}
	}
}
func TestCrushChannelAndMessageAreNotProvenance(t *testing.T) {
	for _, channel := range []string{"", "external"} {
		src := GenericSource{provider: "crush"}
		rows := []GenericEvent{{Session: "s", Table: "sessions", Channel: channel, Facts: map[string]string{}}, {Session: "s", Table: "messages", ID: "m", Role: "user", Text: "Review changes", At: time.Unix(10, 0), Facts: map[string]string{}}}
		if src.classify(rows) != nil || !rows[1].Capabilities().Session || rows[1].Capabilities().Human || rows[1].Capabilities().Attribution || (channel == "") != (rows[1].Text != "") {
			t.Fatal("channel attribution")
		}
	}
}
