package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
)

type allChatsRunner struct{ inner inertStrategyRunner }

func TestChatExportDryRunsDoNotWrite(t *testing.T) {
	for _, file := range []string{"claude-conversations.json", "MyActivity.json", "MyActivity.html"} {
		t.Run(file, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			db := filepath.Join(root, "activity.sqlite")
			var out, diag bytes.Buffer
			code := runImportChats([]string{"--source", filepath.Join("..", "chatexport", "testdata", file), "--account", "personal", "--db", db, "--dry-run"}, &out, &diag)
			if code != 0 {
				t.Fatalf("dry run: %d %s %s", code, out.String(), diag.String())
			}
			if _, err = os.Stat(db); !os.IsNotExist(err) {
				t.Fatalf("dry run wrote database: %v", err)
			}
		})
	}
}

func TestChatExportPartsMoveAndPartialRetention(t *testing.T) {
	for _, format := range []string{"claude", "gemini"} {
		t.Run(format, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(root, "original")
			if err = os.Mkdir(archive, 0700); err != nil {
				t.Fatal(err)
			}
			var names []string
			if format == "claude" {
				raw, err := os.ReadFile(filepath.Join("..", "chatexport", "testdata", "claude-conversations.json"))
				if err != nil {
					t.Fatal(err)
				}
				var items []map[string]any
				if err = json.Unmarshal(raw, &items); err != nil {
					t.Fatal(err)
				}
				other := map[string]any{}
				for k, v := range items[0] {
					other[k] = v
				}
				other["uuid"] = "second-conversation"
				for i, item := range []map[string]any{items[0], other} {
					data, _ := json.Marshal([]any{item})
					name := "conversations.json"
					if i > 0 {
						name = "conversations-1.json"
					}
					names = append(names, name)
					if err = os.WriteFile(filepath.Join(archive, name), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				raw, err := os.ReadFile(filepath.Join("..", "chatexport", "testdata", "MyActivity.json"))
				if err != nil {
					t.Fatal(err)
				}
				var items []json.RawMessage
				if err = json.Unmarshal(raw, &items); err != nil {
					t.Fatal(err)
				}
				for i, item := range items {
					data, _ := json.Marshal([]json.RawMessage{item})
					name := "MyActivity.json"
					if i > 0 {
						name = "MyActivity-1.json"
					}
					names = append(names, name)
					if err = os.WriteFile(filepath.Join(archive, name), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			db := filepath.Join(root, "activity.sqlite")
			importDir := func(dir string) chatGPTImportReport {
				t.Helper()
				var out, diag bytes.Buffer
				if code := runImportChats([]string{"--source", dir, "--account", "personal", "--db", db}, &out, &diag); code != 0 {
					t.Fatalf("import: %d %s %s", code, out.String(), diag.String())
				}
				var report chatGPTImportReport
				if err := json.Unmarshal(out.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
				return report
			}
			first := importDir(archive)
			if first.Added == 0 || first.Files != 2 {
				t.Fatalf("split import: %+v", first)
			}
			moved := filepath.Join(root, "moved")
			if err = os.Rename(archive, moved); err != nil {
				t.Fatal(err)
			}
			second := importDir(moved)
			if second.Added != 0 || second.Repeated != first.Added {
				t.Fatalf("move duplicated records: %+v %+v", first, second)
			}
			ctx := context.Background()
			store, err := activitystore.OpenExistingWritable(ctx, attributionOptions(db))
			if err != nil {
				t.Fatal(err)
			}
			before, err := store.ChatMessages(ctx, format, "personal")
			if err != nil {
				t.Fatal(err)
			}
			if err = store.Close(); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(filepath.Join(moved, names[1])); err != nil {
				t.Fatal(err)
			}
			partial := importDir(moved)
			if partial.Added != 0 || partial.Files != 1 {
				t.Fatalf("partial reimport: %+v", partial)
			}
			store, err = activitystore.OpenExistingWritable(ctx, attributionOptions(db))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			after, err := store.ChatMessages(ctx, format, "personal")
			if err != nil || len(after) != len(before) {
				t.Fatalf("partial export deleted history: %d vs %d %v", len(before), len(after), err)
			}
		})
	}
}

func (r *allChatsRunner) RunStructured(ctx context.Context, request ap.BatchRequest, schema []byte) (ap.StructuredResult, error) {
	start := bytes.Index(request.Prompt, []byte(`{"tasks"`))
	if start < 0 {
		return ap.StructuredResult{}, os.ErrInvalid
	}
	var payload struct {
		Sessions []struct {
			ID string `json:"id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(request.Prompt[start:], &payload); err != nil {
		return ap.StructuredResult{}, err
	}
	rows := make([]map[string]any, 0, len(payload.Sessions))
	for _, session := range payload.Sessions {
		rows = append(rows, map[string]any{"id": session.ID, "primary": "T1", "exceptions": []any{}})
	}
	r.inner.response, _ = json.Marshal(map[string]any{"sessions": rows})
	return r.inner.RunStructured(ctx, request, schema)
}

func TestAllChatExportsStrategyDInertCycle(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(root, "activity.sqlite")
	at := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	chatgpt := filepath.Join(root, "conversations.json")
	conversation := map[string]any{"id": "chatgpt-demo", "title": "Release notes", "current_node": "u", "mapping": map[string]any{"u": map[string]any{"id": "u", "parent": nil, "children": []string{}, "message": map[string]any{"id": "m", "author": map[string]any{"role": "user"}, "create_time": float64(at.Unix()), "content": map[string]any{"parts": []string{"Prepare the release notes"}}}}}}
	raw, _ := json.Marshal([]any{conversation})
	if err = os.WriteFile(chatgpt, raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, format string }{
		{chatgpt, "chatgpt"},
		{filepath.Join("..", "chatexport", "testdata", "claude-conversations.json"), "claude"},
		{filepath.Join("..", "chatexport", "testdata", "MyActivity.json"), "gemini"},
	} {
		var out, diag bytes.Buffer
		if code := runImportChats([]string{"--source", tc.path, "--account", "personal", "--db", db}, &out, &diag); code != 0 {
			t.Fatalf("%s import: %d %s %s", tc.format, code, out.String(), diag.String())
		}
		var report chatGPTImportReport
		if err = json.Unmarshal(out.Bytes(), &report); err != nil || report.Format != tc.format || report.Added == 0 {
			t.Fatalf("%s report: %+v %v", tc.format, report, err)
		}
	}
	ctx := context.Background()
	store, err := activitystore.OpenExistingWritable(ctx, attributionOptions(db))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: "human", ActorID: "github:123", TaskKind: "manual", TaskID: "release", URL: "https://example.test/tasks/release", Title: "Release notes", StartUTC: at.Add(-time.Hour), EndUTC: at.Add(time.Hour), KnownMS: at.Add(-time.Hour).UnixMilli()}
	transport := clockolitime.TransportSnapshot{Directory: filepath.Join(root, strings.Repeat("b", 32)), Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}}, Repository: clockolitime.RepositoryScope{ID: 42, Branch: "clockoli/users/123", StorageLogin: "alice", HeadSHA: strings.Repeat("a", 40)}, Actors: []clockolitime.TransportActor{{Kind: "human", ID: "github:123", Name: "alice"}}}
	runner := &allChatsRunner{}
	first, unknown, links, err := strategyChatPass(ctx, store, transport, "all", "personal", root, "synthetic-model", runner, at.Add(-24*time.Hour), at.Add(24*time.Hour))
	if err != nil || first.Calls == 0 || len(links) != 5 || unknown != 0 {
		t.Fatalf("first: %+v unknown=%d links=%d err=%v", first, unknown, len(links), err)
	}
	for _, link := range links {
		if link.ExecutionMS != nil || link.NativeTokens != nil {
			t.Fatal("fabricated exported resources")
		}
	}
	before := runner.inner.calls
	steady, _, repeated, err := strategyChatPass(ctx, store, transport, "all", "personal", root, "synthetic-model", runner, at.Add(-24*time.Hour), at.Add(24*time.Hour))
	if err != nil || steady.Calls != 0 || runner.inner.calls != before || len(repeated) != len(links) {
		t.Fatalf("replay: %+v calls=%d links=%d err=%v", steady, runner.inner.calls, len(repeated), err)
	}
}
