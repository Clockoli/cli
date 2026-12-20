package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestStrategyIncrementalProjectionJoinsCollectedClaude(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(root, "session.jsonl")
	body := `{"type":"user","sessionId":"abc","timestamp":"2026-08-26T12:00:00Z","message":{"role":"user","content":[{"type":"text","text":"Review the release"},{"type":"text","text":"and run tests"}]}}` + "\n"
	if err = os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	if _, err = activitycollect.Collect(ctx, store, source); err != nil {
		t.Fatal(err)
	}
	inventory := map[string]attributionsource.Entry{"C1": {Agent: "claude", SourcePath: path, NativeSessionID: "abc"}}
	extracted, err := attributionsource.Extract(ctx, attributionsource.ExtractConfig{Sources: inventory, IdentityKey: []byte(strings.Repeat("k", 32)), CohortStartUTC: "2026-08-25T00:00:00.000Z", CutoffUTC: "2026-08-27T00:00:00.000Z"})
	if err != nil {
		t.Fatal(err)
	}
	events, err := strategyIncrementalEvents(ctx, store, extracted, inventory, time.Date(2026, 8, 25, 0, 0, 0, 0, time.UTC), time.Date(2026, 8, 27, 0, 0, 0, 0, time.UTC))
	if err != nil || len(events) != 1 || events[0].Root != "abc" || !strings.Contains(events[0].Text, "run tests") {
		t.Fatalf("collected native join: %+v, %v", events, err)
	}
}
