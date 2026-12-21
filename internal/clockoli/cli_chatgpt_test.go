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
	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestChatGPTImportStrategyDInertCycle(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(root, "activity.sqlite")
	archive := filepath.Join(root, "conversations.json")
	at := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	conversation := map[string]any{"id": "native-1", "title": "Release notes", "current_node": "a", "mapping": map[string]any{
		"root": map[string]any{"id": "root", "parent": nil, "children": []string{"u"}, "message": nil},
		"u":    map[string]any{"id": "u", "parent": "root", "children": []string{"a"}, "message": map[string]any{"id": "u-msg", "author": map[string]any{"role": "user"}, "create_time": float64(at.Unix()), "content": map[string]any{"parts": []any{"Prepare the release notes"}}}},
		"a":    map[string]any{"id": "a", "parent": "u", "children": []string{}, "message": map[string]any{"id": "a-msg", "author": map[string]any{"role": "assistant"}, "create_time": float64(at.Add(time.Minute).Unix()), "content": map[string]any{"parts": []any{"Draft"}}}},
	}}
	raw, _ := json.Marshal([]any{conversation})
	if err := os.WriteFile(archive, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	if code := runImportChatGPT([]string{"--source", archive, "--account", "personal", "--db", db, "--dry-run"}, &out, &diag); code != 0 {
		t.Fatalf("dry run: %d %s %s", code, out.String(), diag.String())
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("dry run created database: %v", err)
	}
	out.Reset()
	diag.Reset()
	if code := runImportChatGPT([]string{"--source", archive, "--account", "personal", "--db", db}, &out, &diag); code != 0 {
		t.Fatalf("import: %d %s %s", code, out.String(), diag.String())
	}
	store, err := activitystore.OpenExistingWritable(ctx, attributionOptions(db))
	if err != nil {
		t.Fatal(err)
	}
	record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: "human", ActorID: "github:123", TaskKind: "manual", TaskID: "release", URL: "https://example.test/tasks/release", Title: "Release notes", StartUTC: at.Add(-time.Hour), EndUTC: at.Add(time.Hour), KnownMS: at.Add(-time.Hour).UnixMilli()}
	transport := clockolitime.TransportSnapshot{Directory: filepath.Join(root, strings.Repeat("b", 32)), Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}}, Repository: clockolitime.RepositoryScope{ID: 42, Branch: "clockoli/users/123", StorageLogin: "alice", HeadSHA: strings.Repeat("a", 40)}, Actors: []clockolitime.TransportActor{{Kind: "human", ID: "github:123", Name: "alice"}}}
	runner := &inertStrategyRunner{}
	first, unknown, links, err := strategyChatGPTPass(ctx, store, transport, "personal", root, "synthetic-model", runner, at.Add(-24*time.Hour), at.Add(24*time.Hour))
	if err != nil || first.Calls != 1 || first.Published != 1 || runner.calls != 1 || unknown != 0 || len(links) != 1 || links[0].Task == "" {
		t.Fatalf("first pass: %+v unknown=%d links=%+v err=%v", first, unknown, links, err)
	}
	if len(runner.prompts) != 1 || !bytes.Contains(runner.prompts[0], []byte("Prepare the release notes")) {
		t.Fatal("native user instruction absent from Strategy D request")
	}
	linkJSON, _ := json.Marshal(links[0])
	if !bytes.Contains(linkJSON, []byte(`"execution_ms":null`)) || !bytes.Contains(linkJSON, []byte(`"native_tokens":null`)) {
		t.Fatalf("missing resources presented as zero: %s", linkJSON)
	}
	steady, _, again, err := strategyChatGPTPass(ctx, store, transport, "personal", root, "synthetic-model", runner, at.Add(-24*time.Hour), at.Add(24*time.Hour))
	if err != nil || steady.Calls != 0 || steady.Reused != 1 || runner.calls != 1 || len(again) != 1 {
		t.Fatalf("replay: %+v %+v %v", steady, again, err)
	}
	// A second real native message extends the conversation without revisiting
	// the unchanged first case. Editing it later reconsiders only its suffix.
	mapping := conversation["mapping"].(map[string]any)
	mapping["a"].(map[string]any)["children"] = []string{"u2"}
	mapping["u2"] = map[string]any{"id": "u2", "parent": "a", "children": []string{}, "message": map[string]any{"id": "u2-msg", "author": map[string]any{"role": "user"}, "create_time": float64(at.Add(2 * time.Minute).Unix()), "content": map[string]any{"parts": []any{"Continue the release notes"}}}}
	conversation["current_node"] = "u2"
	raw, _ = json.Marshal([]any{conversation})
	if err := os.WriteFile(archive, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var imported, errorsOut bytes.Buffer
	if code := runImportChatGPT([]string{"--source", archive, "--account", "personal", "--db", db}, &imported, &errorsOut); code != 0 {
		t.Fatalf("append import: %s %s", imported.String(), errorsOut.String())
	}
	second, _, links, err := strategyChatGPTPass(ctx, store, transport, "personal", root, "synthetic-model", runner, at.Add(-24*time.Hour), at.Add(24*time.Hour))
	if err != nil || second.Calls != 1 || second.Published != 1 || runner.calls != 2 || len(links) != 2 {
		t.Fatalf("append pass: %+v %+v %v", second, links, err)
	}
	mapping["u2"].(map[string]any)["message"].(map[string]any)["content"] = map[string]any{"parts": []any{"Revise the release notes"}}
	raw, _ = json.Marshal([]any{conversation})
	if err := os.WriteFile(archive, raw, 0600); err != nil {
		t.Fatal(err)
	}
	imported.Reset()
	errorsOut.Reset()
	if code := runImportChatGPT([]string{"--source", archive, "--account", "personal", "--db", db}, &imported, &errorsOut); code != 0 {
		t.Fatalf("edit import: %s %s", imported.String(), errorsOut.String())
	}
	scope := store.ScopedID("clockoli-time-scope", "github:42:clockoli/users/123", "alice", "human", "github:123")
	beforeReview, err := store.ChatGPTLinks(ctx, "personal", scope)
	if err != nil || len(beforeReview) != 1 {
		t.Fatalf("edit retained stale link: %+v %v", beforeReview, err)
	}
	reviewed, _, links, err := strategyChatGPTPass(ctx, store, transport, "personal", root, "synthetic-model", runner, at.Add(-24*time.Hour), at.Add(24*time.Hour))
	if err != nil || reviewed.Calls != 1 || reviewed.Published != 1 || runner.calls != 3 || len(links) != 2 {
		t.Fatalf("edit review: %+v %+v %v", reviewed, links, err)
	}
	summary, err := store.Summary(ctx)
	if err != nil || summary.UsageEvents != 0 {
		t.Fatalf("fabricated native resources: %+v %v", summary, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = activitystore.OpenExistingWritable(ctx, attributionOptions(db))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	steady, _, again, err = strategyChatGPTPass(ctx, store, transport, "personal", root, "synthetic-model", runner, at.Add(-24*time.Hour), at.Add(24*time.Hour))
	if err != nil || steady.Calls != 0 || runner.calls != 3 || len(again) != 2 {
		t.Fatalf("restart: %+v %+v %v", steady, again, err)
	}
}

func TestChatGPTDirectoryPartialAndRetry(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	export := filepath.Join(root, "export")
	if err := os.Mkdir(export, 0700); err != nil {
		t.Fatal(err)
	}
	item := map[string]any{"conversation_id": "same-native-id", "current_node": "u", "mapping": map[string]any{"u": map[string]any{"id": "u", "parent": nil, "message": map[string]any{"id": "m", "author": map[string]any{"role": "user"}, "create_time": 1700000000.25, "content": map[string]any{"parts": []any{"Prepare a guide"}}}}}}
	raw, _ := json.Marshal([]any{item})
	for _, name := range []string{"conversations.json", "conversations-1.json"} {
		if err := os.WriteFile(filepath.Join(export, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(export, "settings.json"), []byte(`{"ignored":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(root, "activity.sqlite")
	var out, diag bytes.Buffer
	if code := runImportChatGPT([]string{"--source", export, "--account", "personal", "--db", db, "--dry-run"}, &out, &diag); code != 0 {
		t.Fatalf("directory dry-run: %s %s", out.String(), diag.String())
	}
	var report chatGPTImportReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Added != 1 || report.Repeated != 1 {
		t.Fatalf("dry-run duplicate estimate: %+v %v", report, err)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("dry-run created database: %v", err)
	}
	out.Reset()
	diag.Reset()
	if code := runImportChatGPT([]string{"--source", export, "--account", "personal", "--db", db}, &out, &diag); code != 0 {
		t.Fatalf("directory import: %s %s", out.String(), diag.String())
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Files != 2 || report.Added != 1 || report.Repeated != 1 {
		t.Fatalf("duplicate files: %+v %v", report, err)
	}
	if err := os.Rename(filepath.Join(export, "conversations.json"), filepath.Join(export, "conversations-3.json")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	if code := runImportChatGPT([]string{"--source", export, "--account", "personal", "--db", db}, &out, &diag); code != 0 {
		t.Fatalf("renamed export: %s %s", out.String(), diag.String())
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Added != 0 || report.Repeated != 2 {
		t.Fatalf("renamed source duplicated: %+v %v", report, err)
	}
	// A corrupted later shard reports partial, then a corrected restart reuses
	// the first shard and preserves its native observation identity.
	if err := os.WriteFile(filepath.Join(export, "conversations-1.json"), []byte(`[{`), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	if code := runImportChatGPT([]string{"--source", export, "--account", "personal", "--db", db}, &out, &diag); code != 1 {
		t.Fatalf("corrupt shard accepted: %d %s", code, out.String())
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "partial" {
		t.Fatalf("partial status: %+v %v", report, err)
	}
	if err := os.WriteFile(filepath.Join(export, "conversations-1.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diag.Reset()
	if code := runImportChatGPT([]string{"--source", export, "--account", "personal", "--db", db}, &out, &diag); code != 0 {
		t.Fatalf("retry: %s %s", out.String(), diag.String())
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Added != 0 || report.Repeated != 2 {
		t.Fatalf("retry duplication: %+v %v", report, err)
	}
}
