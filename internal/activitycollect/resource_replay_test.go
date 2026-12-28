//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64))

package activitycollect

import (
	"context"
	"github.com/Clockoli/cli/pkg/ai"
	"path/filepath"
	"testing"
	"time"
)

func TestResourceAbsentHermes(t *testing.T) {
	s, _, _ := fixture(t)
	if e := CollectLinkedHermes(context.Background(), s, filepath.Join(t.TempDir(), "unused.db"), time.Unix(1, 0), time.Unix(2, 0)); e != nil {
		t.Fatal(e)
	}
}

func TestCodexReconstructedBoundary(t *testing.T) {
	s, _, _ := fixture(t)
	id := s.ScopedID("file")
	mk := func(kind, turn string, at int64) ai.LocalActivityRecord {
		return ai.LocalActivityRecord{Kind: kind, SessionID: "s", TurnID: turn, Timestamp: time.UnixMilli(at)}
	}
	rs := []ai.LocalActivityRecord{mk("message", "", 1), mk("task_started", "a", 2), mk("user_receipt", "a", 2), mk("message", "", 3), mk("token_count", "", 4), mk("message", "", 500000), mk("task_complete", "a", 500001), mk("task_started", "b", 500001), mk("user_receipt", "b", 500001), mk("message", "", 800000), mk("task_complete", "b", 900000)}
	for i := range rs {
		rs[i].Offset = int64(i + 1)
	}
	for _, i := range []int{0, 5} {
		rs[i].Role = "user"
		rs[i].NodeID = "again"
	}
	for _, i := range []int{2, 8} {
		rs[i].NodeID = "again"
	}
	for _, i := range []int{3, 9} {
		rs[i].Role = "assistant"
	}
	links := map[string]string{}
	for _, off := range []string{"1", "6"} {
		links[s.ScopedID("observation", id, off, "message", "user")] = s.ScopedID("session", "codex", "s")
	}
	got, _ := codexSpans(s, id, links, rs, nil)
	if len(got) != 2 || got[0].Start != 2 || got[0].End != 4 || got[1].Start != 500001 || got[1].End != 800000 || got[0].Evidence == got[1].Evidence {
		t.Fatal(got)
	}
	got, _ = codexSpans(s, id, links, rs[:10], nil)
	if len(got) != 1 {
		t.Fatal(got)
	}
	rs[8].NodeID = "other"
	if len(orderedCodex(rs)) != len(rs) || orderedCodex(rs)[5].Role != "user" {
		t.Fatal("unverified move")
	}
}

func TestCodexMultiReceipt(t *testing.T) {
	s, _, _ := fixture(t)
	id := s.ScopedID("file")
	links := map[string]string{}
	rs := []ai.LocalActivityRecord{{Kind: "task_started", TurnID: "r"}, {Role: "user"}, {Kind: "user_receipt", TurnID: "r"}, {Role: "user"}, {Kind: "user_receipt", TurnID: "r"}, {Kind: "token_count", Usage: &ai.LocalActivityUsage{}}, {Kind: "task_complete", TurnID: "r"}}
	for i := range rs {
		rs[i].Offset = int64(i + 1)
		rs[i].Timestamp = time.UnixMilli(rs[i].Offset)
		rs[i].SessionID = "s"
	}
	for _, off := range []string{"2", "4"} {
		links[s.ScopedID("observation", id, off, "message", "user")] = s.ScopedID("session", "codex", "s")
	}
	got, _ := codexSpans(s, id, links, rs, nil)
	if len(got) != 1 || len(got[0].Dependencies) != 2 {
		t.Fatal(got)
	}
	rs[6].Kind = "turn_aborted"
	got, _ = codexSpans(s, id, links, rs, nil)
	if len(got) != 1 || !got[0].Interrupted || got[0].VerifiedAbort {
		t.Fatal(got)
	}
	rs[6].Status = "aborted"
	native := int64(7)
	rs[6].DurationMS = &native
	got, _ = codexSpans(s, id, links, rs, nil)
	if len(got) != 1 || !got[0].VerifiedAbort || got[0].Start != 1 || got[0].End != 7 {
		t.Fatal(got)
	}
	invalid := int64(2000)
	rs[6].DurationMS = &invalid
	got, _ = codexSpans(s, id, links, rs, nil)
	if len(got) != 1 || got[0].VerifiedAbort {
		t.Fatal(got)
	}
	delete(links, got[0].Evidence)
	if got, _ = codexSpans(s, id, links, rs, nil); len(got) != 0 {
		t.Fatal(got)
	}
}
