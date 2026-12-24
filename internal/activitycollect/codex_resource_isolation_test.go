//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestConflictingResponseDoesNotSuppressIndependentTurn(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	spans := []activitystore.InstructionSpan{{First: 1, Last: 10}, {First: 10, Last: 20}}
	starts := []ai.LocalActivityRecord{{Kind: "task_started", Offset: 1, TurnID: "first", SessionID: "session"}, {Kind: "task_started", Offset: 10, TurnID: "later", SessionID: "session"}}
	one, two := int64(1), int64(2)
	responses := []ai.LocalActivityRecord{
		{Offset: 2, TurnID: "first", SessionID: "session", NativeKey: "conflict", Usage: &ai.LocalActivityUsage{Input: &one}},
		{Offset: 3, TurnID: "first", SessionID: "session", NativeKey: "conflict", Usage: &ai.LocalActivityUsage{Input: &two}},
		{Offset: 12, TurnID: "later", SessionID: "session", NativeKey: "good", Usage: &ai.LocalActivityUsage{Input: &two}},
	}
	if err := bindResponses(store, spans, starts, responses); !errors.Is(err, ErrNativeResourceDeferred) {
		t.Fatalf("conflict not diagnosed: %v", err)
	}
	if len(spans[0].Responses) != 0 || len(spans[1].Responses) != 1 || *spans[1].Responses[0].Input != two {
		t.Fatalf("dependent and independent measurements were mixed: %+v", spans)
	}
}
