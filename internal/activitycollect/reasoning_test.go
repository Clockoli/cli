//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestCodexConfiguredEffortRequiresHomogeneousOperation(t *testing.T) {
	start := ai.LocalActivityRecord{SessionID: "main", TurnID: "1", Offset: 5}
	contexts := []ai.LocalActivityRecord{{SessionID: "main", TurnID: "1", Offset: 10, Model: "model", Effort: "high"}}
	cases := []struct {
		name    string
		updates []ai.LocalActivityRecord
		receipt int64
		want    string
	}{
		{name: "configured before receipt", receipt: 20, want: "high"},
		{name: "setting change in shared operation", receipt: 20, updates: []ai.LocalActivityRecord{{SessionID: "main", Offset: 25, Effort: "medium"}}},
		{name: "setting change in another session", receipt: 20, updates: []ai.LocalActivityRecord{{SessionID: "worker", Offset: 25, Effort: "medium"}}, want: "high"},
		{name: "setting change after completion", receipt: 20, updates: []ai.LocalActivityRecord{{SessionID: "main", Offset: 35, Effort: "medium"}}, want: "high"},
		{name: "first setting only after receipt", receipt: 8},
		{name: "no verified receipt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, got := codexSpanConfiguration(start, 30, tc.receipt, contexts, tc.updates)
			if got != tc.want {
				t.Fatalf("effort %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClaudeReasoningUsesNativeRequestAndPreservesAccounting(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: dir, DBPath: filepath.Join(dir, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(dir, "history.jsonl")
	raw := `{"type":"user","sessionId":"s","uuid":"u","timestamp":"2026-12-15T10:00:00Z","message":{"role":"user","content":[{"type":"text"}]}}
{"type":"api-request","sessionId":"s","id":"api","timestamp":"2026-12-15T10:00:01Z","params":{"model":"opus","output_config":{"effort":"medium"},"thinking":{"type":"adaptive"}}}
{"type":"assistant","sessionId":"s","uuid":"a","parentUuid":"u","requestRef":"api","timestamp":"2026-12-15T10:00:02Z","message":{"id":"msg","role":"assistant","model":"opus","stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":4,"output_tokens_details":{"thinking_tokens":3}}}}
{"type":"assistant","sessionId":"s","uuid":"worker","parentUuid":"u","requestRef":"api","isSidechain":true,"timestamp":"2026-12-15T10:00:03Z","message":{"id":"work","role":"assistant","model":"opus","usage":{"input_tokens":5,"output_tokens":4}}}
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	ctx := context.Background()
	ordinary, err := ai.ReadLocalClaudeSource(ctx, source, ai.ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	proof, err := ai.ReadClaudeReasoningPage(ctx, source, ai.ClockoliJSONLCursor{})
	if err != nil || proof.Cursor != ordinary.Cursor || len(proof.Records) != len(ordinary.Records)+1 {
		t.Fatalf("native proof changed accounting cursor: %v", err)
	}
	configs := claudeReasoning(store, "source", proof.Records)
	if len(configs) != 3 {
		t.Fatalf("want request, operation, usage only: %+v", configs)
	}
	for _, row := range configs {
		if row.Model != "opus" || row.Config.Effort != "medium" || row.Config.Evidence != "api-request" {
			t.Fatal(row)
		}
	}
}
