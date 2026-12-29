//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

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

func TestCodexAddressedModelsWithSharedOrMissingResources(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const source = "source"
	const session = "session"
	var records []ai.LocalActivityRecord
	linked := map[string]string{}
	add := func(kind, turn, role, model string) string {
		offset := int64(len(records)+1) * 100
		records = append(records, ai.LocalActivityRecord{Kind: kind, TurnID: turn, Role: role, Model: model,
			SessionID: session, Timestamp: time.UnixMilli(1000 + offset), Offset: offset})
		if role != "user" {
			return ""
		}
		ev := store.ScopedID("observation", source, strconv.FormatInt(offset, 10), "message", "user")
		linked[ev] = store.ScopedID("session", "codex", session)
		return ev
	}
	add("task_started", "first", "", "")
	first := add("message", "", "user", "")
	add("turn_context", "first", "", "openai/requested")
	add("message", "", "assistant", "")
	steer := add("message", "", "user", "")
	add("task_complete", "first", "", "")
	add("task_started", "changed", "", "")
	add("turn_context", "another-turn", "", "foreign/model")
	add("turn_context", "changed", "", "custom/next")
	followup := add("message", "", "user", "")
	add("task_complete", "changed", "", "")
	add("task_started", "unknown", "", "")
	unknown := add("message", "", "user", "")
	add("task_complete", "unknown", "", "")
	models := map[string]string{}
	spans, _ := codexSpans(store, source, linked, records, nil, models)
	if models[first] != "openai/requested" || models[steer] != "openai/requested" || models[followup] != "custom/next" || models[unknown] != "" {
		t.Fatalf("addressed model evidence was lost or crossed a turn boundary: %v", models)
	}
	for _, span := range spans {
		if span.Evidence == first || span.Evidence == steer {
			t.Fatal("ambiguous duration must not be assigned merely because the addressed model is known")
		}
	}
}
