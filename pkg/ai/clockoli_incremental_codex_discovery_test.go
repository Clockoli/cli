package ai

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalCodexSourcesPreservesEveryPathWithSameSessionID(t *testing.T) {
	root := t.TempDir()
	meta := `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"shared"}}` + "\n"
	paths := []string{
		filepath.Join(root, "sessions", "2026", "rollout-one.jsonl"),
		filepath.Join(root, "archived_sessions", "rollout-two.jsonl"),
	}
	for i, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"turn-` + string(rune('a'+i)) + `"}}` + "\n"
		if err := os.WriteFile(path, []byte(meta+line), 0600); err != nil {
			t.Fatal(err)
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		paths[i] = canonical
	}
	// Repeated roots and an alias must not create duplicate cursors.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	sources, err := localCodexSourcesFromRoots(context.Background(), []string{root, root, alias})
	if err != nil || len(sources) != 2 {
		t.Fatalf("expected exactly two distinct paths: %d, %v", len(sources), err)
	}
	aliasFirst, err := localCodexSourcesFromRoots(context.Background(), []string{alias, root})
	if err != nil || len(aliasFirst) != len(sources) {
		t.Fatal("aliased root changed the source set", err)
	}
	for i := range sources {
		if aliasFirst[i].Path != sources[i].Path {
			t.Fatal("source identity depends on root enumeration order")
		}
	}
	cursors := make(map[string]ClockoliJSONLCursor)
	for _, source := range sources {
		if source.Harness != "codex" || source.Type != "jsonl" {
			t.Fatal("invalid discovery descriptor")
		}
		read, err := ReadLocalCodexSource(context.Background(), source, ClockoliJSONLCursor{})
		if err != nil || len(read.Records) != 1 || read.Records[0].SessionID != "shared" {
			t.Fatal("distinct session file not read", err)
		}
		cursors[source.Path] = read.Cursor
	}
	for _, path := range paths {
		if _, ok := cursors[path]; !ok {
			t.Fatal("missing canonical source path")
		}
		fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = fh.WriteString(`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"task_complete","turn_id":"late"}}` + "\n")
		if err != nil {
			t.Fatal(err)
		}
		if err := fh.Close(); err != nil {
			t.Fatal(err)
		}
		late, err := ReadLocalCodexSource(context.Background(), LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}, cursors[path])
		if err != nil || len(late.Records) != 1 || late.Records[0].Kind != "task_complete" {
			t.Fatal("late event not retained for independent source", err)
		}
	}
}

func TestLocalCodexSourcesFailsClosedOnDiscoveryFailure(t *testing.T) {
	for _, scenario := range []string{"not-directory", "non-directory-ancestor", "unwalked-symlink"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "sessions")
			if scenario == "not-directory" {
				if err := os.WriteFile(path, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if scenario == "non-directory-ancestor" {
				blocked := filepath.Join(root, "blocked")
				if err := os.WriteFile(blocked, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
				root = filepath.Join(blocked, "nested")
			} else {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), filepath.Join(path, "unwalked")); err != nil {
					t.Fatal(err)
				}
			}
			sources, err := localCodexSourcesFromRoots(context.Background(), []string{root})
			if err == nil || len(sources) != 0 || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), path) {
				t.Fatal("discovery failure must be explicit and sanitized")
			}
		})
	}
}
