//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"github.com/Clockoli/cli/pkg/ai"
	"reflect"
	"testing"
	"time"
)

func TestInstructionExcludesNestedWork(t *testing.T) {
	got := parentOnly(100, 1000, [][2]int64{{400, 600}, {200, 500}, {50, 101}, {801, 1200}})
	if !reflect.DeepEqual(got, [][2]int64{{101, 200}, {600, 801}}) {
		t.Fatal(got)
	}
}
func TestCodexLifetimeFromVerifiedSourceOrder(t *testing.T) {
	s, _, _ := fixture(t)
	id := s.ScopedID("file")
	d := int64(480)
	records := []ai.LocalActivityRecord{
		{SessionID: "s", TurnID: "t", Kind: "task_started", Offset: 1, Timestamp: time.UnixMilli(100)},
		{SessionID: "s", Role: "user", Kind: "message", Offset: 2, Timestamp: time.UnixMilli(103), ContextOnly: true},
		{SessionID: "s", Role: "user", Kind: "message", Offset: 3, Timestamp: time.UnixMilli(105)},
		{SessionID: "s", Kind: "token_count", Offset: 4, Timestamp: time.UnixMilli(400)},
		{SessionID: "s", TurnID: "t", Kind: "task_complete", Offset: 5, Timestamp: time.UnixMilli(590), DurationMS: &d}}
	linked := map[string]string{s.ScopedID("observation", id, "3", "message", "user"): s.ScopedID("session", "codex", "s")}
	got, unallocated := codexSpans(s, id, linked, records, nil)
	if len(unallocated) != 0 || len(got) != 1 || got[0].Start != 110 || got[0].End != 590 || got[0].First != 1 || got[0].Last != 5 {
		t.Fatal(got)
	}
	if spans, extra := codexSpans(s, id, linked, records[:4], nil); len(spans) != 0 || len(extra) != 0 {
		t.Fatal("running")
	}
	records[4].Kind = "turn_aborted"
	if spans, extra := codexSpans(s, id, linked, records, nil); len(spans) != 0 || len(extra) != 0 {
		t.Fatal("aborted")
	}
	records[4].Kind = "task_complete"
	records[1].ContextOnly = false
	if spans, extra := codexSpans(s, id, linked, records, nil); len(spans) != 0 || len(extra) != 1 || linked[extra[0]] == "" {
		t.Fatal("expected a linked completion without a per-user allocation")
	}
	linked[s.ScopedID("observation", id, "2", "message", "user")] = s.ScopedID("session", "codex", "s")
	if spans, extra := codexSpans(s, id, linked, records, nil); len(spans) != 0 || len(extra) != 2 || extra[0] == extra[1] {
		t.Fatal("lost one of two verified messages")
	}
}

// A receipt envelope can own tokens independently of displayed execution and
// an older transcript can identify its complete direct cohort by source order.
func TestCodexResponseOwnershipWithoutExecutionOrUserReceipts(t *testing.T) {
	store, _, _ := fixture(t)
	source := store.ScopedID("fixture-source")
	session := store.ScopedID("session", "codex", "native")
	first := store.ScopedID("observation", source, "2", "message", "user")
	second := store.ScopedID("observation", source, "3", "message", "user")
	linked := map[string]string{first: session, second: session}
	badDuration, input, output := int64(18000), int64(230), int64(17)
	records := []ai.LocalActivityRecord{
		{SessionID: "native", TurnID: "turn", Kind: "task_started", Offset: 1, Timestamp: time.UnixMilli(3000)},
		{SessionID: "native", Role: "user", Kind: "message", Offset: 2, Timestamp: time.UnixMilli(3001)},
		{SessionID: "native", Role: "user", Kind: "message", Offset: 3, Timestamp: time.UnixMilli(3100)},
		{SessionID: "native", TurnID: "turn", Kind: "task_complete", Offset: 5, Timestamp: time.UnixMilli(5000), DurationMS: &badDuration},
	}
	receipts := []ai.LocalActivityRecord{{SessionID: "native", TurnID: "turn", Offset: 4, NativeKey: "provider-response",
		Model: "vendor/actual", Usage: &ai.LocalActivityUsage{Input: &input, Output: &output}}}
	spans, _ := codexSpans(store, source, linked, records, receipts)
	if len(spans) != 1 || spans[0].Basis != "usage-only" || !reflect.DeepEqual(spans[0].Dependencies, []string{first, second}) {
		t.Fatalf("receipt ownership lost: %+v", spans)
	}
	if err := bindResponses(store, spans, records, receipts); err != nil || len(spans[0].Responses) != 1 || spans[0].Responses[0].Model != "vendor/actual" {
		t.Fatalf("native response lost: %+v, %v", spans, err)
	}
	delete(linked, second)
	if spans, _ := codexSpans(store, source, linked, records, receipts); len(spans) != 0 {
		t.Fatalf("unlinked direct input silently included: %+v", spans)
	}
}
