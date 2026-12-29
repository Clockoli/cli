package ai

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalClaudeScanIncludesSessionsBeforeLargeTranscriptTail(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	path := filepath.Join(root, "projects", "fixture", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var transcript strings.Builder
	transcript.WriteString("{\"type\":\"user\",\"timestamp\":\"2026-11-25T17:00:00Z\",\"sessionId\":\"early\",\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"synthetic\"}]}}\n")
	filler := "{\"type\":\"unknown\",\"payload\":\"" + strings.Repeat("x", 1024) + "\"}\n"
	for range 11000 {
		transcript.WriteString(filler)
	}
	// A single large tool result must not make the later session disappear.
	transcript.WriteString("{\"type\":\"unknown\",\"payload\":\"" + strings.Repeat("y", 11*1024*1024) + "\"}\n")
	transcript.WriteString("{\"type\":\"user\",\"timestamp\":\"2026-11-25T17:00:02Z\",\"sessionId\":\"late\",\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"synthetic\"}]}}\n")
	if err := os.WriteFile(path, []byte(transcript.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	hh, err := LocalScan(context.Background(), "claude", filepath.Join(root, "cache"), time.Unix(1795626000, 0))
	if err != nil {
		t.Fatal(err)
	}
	sessions := make(map[string]bool)
	for _, h := range hh {
		if h.AISession != "" {
			sessions[h.AISession] = true
		}
	}
	if !sessions["early"] || !sessions["late"] {
		t.Fatalf("large transcript lost an earlier session; observed=%d", len(sessions))
	}
}

func TestLocalClaudeScanAccountsForTerminalAssistantUsage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	path := filepath.Join(root, "projects", "fixture", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := "{\"type\":\"user\",\"timestamp\":\"2026-11-25T17:00:00Z\",\"sessionId\":\"session\",\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"synthetic\"}]}}\n" +
		"{\"type\":\"assistant\",\"timestamp\":\"2026-11-25T17:00:01Z\",\"sessionId\":\"session\",\"message\":{\"id\":\"msg-1\",\"role\":\"assistant\",\"usage\":{\"input_tokens\":10,\"cache_creation_input_tokens\":2,\"cache_read_input_tokens\":3,\"output_tokens\":4}}}\n"
	if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	hh, err := LocalScan(context.Background(), "claude", filepath.Join(root, "cache"), time.Unix(1795626000, 0))
	if err != nil {
		t.Fatal(err)
	}
	var input, cached, output int64
	for _, h := range hh {
		input += h.AIInputTokens
		cached += h.AICachedInputTokens
		output += h.AIOutputTokens
	}
	if input != 12 || cached != 3 || output != 4 {
		t.Fatalf("terminal usage was lost: input=%d cached=%d output=%d", input, cached, output)
	}
}

func TestLocalClaudeScanPreservesRecordsAroundOversizedLine(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	path := filepath.Join(root, "projects", "fixture", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := "{\"type\":\"user\",\"timestamp\":\"2026-11-25T17:00:00Z\",\"sessionId\":\"early\",\"message\":{\"role\":\"user\",\"content\":\"synthetic\"}}\n" +
		"{\"type\":\"unknown\",\"payload\":\"" + strings.Repeat("x", 17*1024*1024) + "\"}\n" +
		"{\"type\":\"user\",\"timestamp\":\"2026-11-25T17:00:02Z\",\"sessionId\":\"late\",\"message\":{\"role\":\"user\",\"content\":\"synthetic\"}}\n"
	if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	hh, err := LocalScan(context.Background(), "claude", filepath.Join(root, "cache"), time.Unix(1795626000, 0))
	if err != nil {
		t.Fatal(err)
	}
	sessions := make(map[string]bool)
	for _, h := range hh {
		sessions[h.AISession] = true
	}
	if !sessions["early"] || !sessions["late"] {
		t.Fatalf("oversized unknown record lost valid observations; observed=%d", len(sessions))
	}
}
