package clockolitime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const id = "01K3X7Q8N8F4J7R2JQZ5AKP1MD"

func record() map[string]any {
	return map[string]any{
		"schema_version": 1, "id": id, "record_type": "work",
		"actor":       map[string]any{"kind": "human", "id": "github:42", "name": "alice"},
		"work_item":   map[string]any{"kind": "github_issue", "id": "url:https://github.com/acme/foo/issues/123", "url": "https://github.com/acme/foo/issues/123", "title": "Fix"},
		"activity":    map[string]any{"state": "completed", "started_at": "2026-08-26T08:15:00.123Z", "ended_at": "2026-08-26T09:42:00.456Z", "local_date": "2026-08-26", "timezone": "Europe/Berlin"},
		"producer":    map[string]any{"kind": "browser_extension", "name": "clockoli-chrome", "version": "1.0"},
		"description": "", "metadata": map[string]any{}, "metrics": map[string]any{}, "created_at": "2026-08-26T08:15:00.123Z", "updated_at": "2026-08-26T09:42:00.456Z",
	}
}
func encoded(v any) string { b, _ := json.Marshal(v); return string(b) }
func put(t *testing.T, root, name, content string) string {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}
func directory(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	put(t, root, ".clockoli/user.json", `{"version":1,"githubUserId":42,"storageLogin":"alice"}`)
	index(t, root, map[string]any{})
	return root
}
func index(t *testing.T, root string, tasks map[string]any) {
	t.Helper()
	put(t, root, ".clockoli/tasks.json", encoded(map[string]any{"version": 1, "storageLogin": "alice", "tasks": tasks}))
}
func summary(ids []string, seconds int64) map[string]any {
	return map[string]any{"totalSeconds": seconds, "sessionCount": len(ids), "recordIds": ids}
}
func indexedRecord(t *testing.T, root string, r map[string]any) {
	t.Helper()
	put(t, root, "times/2026-08/alice.jsonl", encoded(r)+"\n")
	index(t, root, map[string]any{r["work_item"].(map[string]any)["url"].(string): summary([]string{r["id"].(string)}, 5220)})
}
func TestLoadCompleteAndPartial(t *testing.T) {
	root := directory(t)
	p := put(t, root, "times/2026-08/alice.jsonl", encoded(record())+"\n")
	index(t, root, map[string]any{"https://github.com/acme/foo/issues/123": summary([]string{id}, 5220)})
	got, err := Load(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete || got.ActorKind != "human" || got.ActorID != "github:42" || got.Login != "alice" || len(got.Entries) != 1 {
		t.Fatalf("unexpected snapshot: %+v", got)
	}
	e := got.Entries[0]
	if e.RecordID != id || e.TaskKind != "github_issue" || e.TaskURL != "https://github.com/acme/foo/issues/123" || e.Repository != "acme/foo" || e.StartMS != 1787732100123 || e.EndMS != 1787737320456 {
		t.Fatalf("unexpected entry: %+v", e)
	}
	partial, err := Load(p, false)
	if err != nil || partial.Complete || partial.Login != "alice" || len(partial.Entries) != 1 {
		t.Fatalf("partial: %+v %v", partial, err)
	}
	empty := directory(t)
	got, err = Load(empty, true)
	if err != nil || !got.Complete || got.ActorID != "github:42" || got.Login != "alice" || len(got.Entries) != 0 {
		t.Fatalf("empty scope: %+v %v", got, err)
	}
	if _, err = Load(p, true); err == nil {
		t.Fatal("file must not claim complete")
	}
}

func TestLoadCompleteReportsAndValidatesRunningRecord(t *testing.T) {
	root := directory(t)
	r := record()
	a := r["activity"].(map[string]any)
	a["state"] = "running"
	a["ended_at"] = nil
	pretty, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := put(t, root, "active/alice.json", string(pretty)+"\n")
	s, err := Load(root, true)
	if err != nil || s.RunningExcluded != 1 || len(s.Entries) != 0 {
		t.Fatalf("running record must be explicit but not matched: %+v %v", s, err)
	}
	put(t, filepath.Dir(path), "alice.json", `{"activity":{"state":"running"}}`+"\n")
	if _, err := Load(root, true); err == nil {
		t.Fatal("malformed running record silently ignored")
	}
}
func TestCompleteDirectoryScaffolding(t *testing.T) {
	root := directory(t)
	put(t, root, "active/.gitkeep", "")
	put(t, root, "times/.gitkeep", "")
	r := record()
	put(t, root, "times/2026-08/alice.jsonl", encoded(r)+"\n")
	index(t, root, map[string]any{r["work_item"].(map[string]any)["url"].(string): summary([]string{id}, 5220)})
	got, err := Load(root, true)
	if err != nil || len(got.Entries) != 1 || got.RunningExcluded != 0 {
		t.Fatalf("valid personal-branch scaffolding rejected: entries=%d running=%d err=%v", len(got.Entries), got.RunningExcluded, err)
	}
	for _, name := range []string{"active/.gitkeep", "times/.gitkeep"} {
		t.Run(name, func(t *testing.T) {
			put(t, root, name, "unexpected content")
			if _, err := Load(root, true); err == nil {
				t.Fatal("accepted nonempty placeholder")
			}
			put(t, root, name, "")
		})
	}
	active := record()
	active["activity"].(map[string]any)["state"] = "running"
	active["activity"].(map[string]any)["ended_at"] = nil
	pretty, err := json.MarshalIndent(active, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "active/alice.json", string(pretty)+"\n")
	got, err = Load(root, true)
	if err != nil || len(got.Entries) != 1 || got.RunningExcluded != 1 {
		t.Fatalf("placeholder and running timer rejected: entries=%d running=%d err=%v", len(got.Entries), got.RunningExcluded, err)
	}
}
func TestGenericGitHubSubpageIsNotAnIssueIdentity(t *testing.T) {
	const url = "https://github.com/acme/foo/pull/123/commits"
	r := record()
	item := r["work_item"].(map[string]any)
	item["kind"] = "url"
	item["id"] = "url:" + url
	item["url"] = url
	p := put(t, t.TempDir(), "scope.jsonl", encoded(r)+"\n")
	got, err := Load(p, false)
	if err != nil || len(got.Entries) != 1 || got.Entries[0].Repository != "" {
		t.Fatalf("valid generic GitHub URL rejected or assigned an issue repository: count=%d err=%v", len(got.Entries), err)
	}
	item["kind"] = "github_pr"
	put(t, filepath.Dir(p), "scope.jsonl", encoded(r)+"\n")
	if _, err := Load(p, false); err == nil {
		t.Fatal("accepted a noncanonical GitHub pull-request identity")
	}
}

func TestImportedBareTaskIdentity(t *testing.T) {
	const identity = "acme/example-project/fix-last-block"
	r := record()
	item := r["work_item"].(map[string]any)
	item["kind"] = "url"
	item["id"] = "url:" + identity
	item["url"] = identity
	root := directory(t)
	put(t, root, "times/2026-08/alice.jsonl", encoded(r)+"\n")
	put(t, root, ".clockoli/tasks.json", encoded(map[string]any{
		"version": 1, "storageLogin": "alice", "tasks": map[string]any{
			identity: map[string]any{"totalSeconds": 5220, "sessionCount": 1, "recordIds": []string{id}},
		},
	}))
	got, err := Load(root, true)
	if err != nil || len(got.Entries) != 1 {
		t.Fatalf("imported identity rejected: %+v %v", got, err)
	}
	e := got.Entries[0]
	if e.TaskKind != "url" || e.TaskID != "url:"+identity || e.TaskURL != identity || e.Repository != "" {
		t.Fatalf("imported task changed identity or gained a guessed repository: %+v", e)
	}
}

func TestRejectMalformedBareIdentity(t *testing.T) {
	for _, identity := range []string{
		"acme--bad/NexusRepo/task", "acme/.hidden/task", "acme/NexusRepo/task--slug",
		"acme/NexusRepo/task_underscore", "acme/NexusRepo/task/extra", "acme/NexusRepo/", "acme/NexusRepo/task?token=secret",
	} {
		t.Run(identity, func(t *testing.T) {
			r := record()
			item := r["work_item"].(map[string]any)
			item["kind"] = "url"
			item["id"] = "url:" + identity
			item["url"] = identity
			root := directory(t)
			put(t, root, "times/2026-08/alice.jsonl", encoded(r)+"\n")
			if _, err := Load(root, true); err == nil {
				t.Fatal("accepted malformed bare identity")
			}
			put(t, root, "times/2026-08/alice.jsonl", encoded(record())+"\n")
			put(t, root, ".clockoli/tasks.json", encoded(map[string]any{
				"version": 1, "storageLogin": "alice", "tasks": map[string]any{
					identity: map[string]any{"totalSeconds": 1, "sessionCount": 1, "recordIds": []string{id}},
				},
			}))
			if _, err := Load(root, true); err == nil {
				t.Fatal("accepted malformed bare index identity")
			}
		})
	}
}

func TestUnicodeTitleUsesClockoliCodeUnitLimit(t *testing.T) {
	r := record()
	r["work_item"].(map[string]any)["title"] = strings.Repeat("😀", 150)
	p := put(t, t.TempDir(), "scope.jsonl", encoded(r)+"\n")
	got, err := Load(p, false)
	if err != nil || len(got.Entries) != 1 {
		t.Fatalf("valid 300-code-unit title rejected: %+v %v", got, err)
	}
	r["work_item"].(map[string]any)["title"] = strings.Repeat("😀", 151)
	put(t, filepath.Dir(p), "scope.jsonl", encoded(r)+"\n")
	if _, err := Load(p, false); err == nil {
		t.Fatal("accepted title longer than Clockoli's 300 code units")
	}
}

func TestStoredKindIsMetadataAndDescriptionUsesCodeUnits(t *testing.T) {
	r := record()
	r["work_item"].(map[string]any)["kind"] = "imported"
	p := put(t, t.TempDir(), "scope.jsonl", encoded(r)+"\n")
	if _, err := Load(p, false); err != nil {
		t.Fatalf("Clockoli accepts a nonempty stored work-item kind: %v", err)
	}
	r["description"] = strings.Repeat("😀", 1001)
	put(t, filepath.Dir(p), "scope.jsonl", encoded(r)+"\n")
	if _, err := Load(p, false); err == nil {
		t.Fatal("accepted description exceeding 2000 UTF-16 code units")
	}
}

func TestRejectInvalidRecord(t *testing.T) {
	cases := map[string]func(map[string]any){
		"schema": func(r map[string]any) { r["schema_version"] = 2 }, "missing": func(r map[string]any) { delete(r, "producer") },
		"running":     func(r map[string]any) { r["activity"].(map[string]any)["state"] = "running" },
		"time":        func(r map[string]any) { r["activity"].(map[string]any)["started_at"] = "2026-02-30T08:15:00Z" },
		"inverted":    func(r map[string]any) { r["activity"].(map[string]any)["ended_at"] = "2026-08-26T07:00:00Z" },
		"partition":   func(r map[string]any) { r["activity"].(map[string]any)["local_date"] = "2026-09-26" },
		"credentials": func(r map[string]any) { r["work_item"].(map[string]any)["url"] = "https://secret@example.com/a" },
		"noncanonical": func(r map[string]any) {
			r["work_item"].(map[string]any)["url"] = "https://github.com/acme/foo/issues/123?x=1"
		},
		"unnormalizedTitle": func(r map[string]any) { r["work_item"].(map[string]any)["title"] = " Fix	 task " },
		"zeroYearDate":      func(r map[string]any) { r["activity"].(map[string]any)["local_date"] = "0000-08-26" },
		"zeroYearTime":      func(r map[string]any) { r["activity"].(map[string]any)["started_at"] = "0000-08-26T08:15:00Z" },
		"badActor":          func(r map[string]any) { r["actor"].(map[string]any)["id"] = "github:99" },
		"invalidTimezone":   func(r map[string]any) { r["activity"].(map[string]any)["timezone"] = "Mars/Nope" },
		"localTimezone":     func(r map[string]any) { r["activity"].(map[string]any)["timezone"] = "Local" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := record()
			mutate(r)
			root := directory(t)
			put(t, root, "times/2026-08/alice.jsonl", encoded(r)+"\n")
			if _, err := Load(root, true); err == nil {
				t.Fatal("accepted invalid record")
			}
		})
	}
}
func TestRejectWholeSnapshot(t *testing.T) {
	cases := map[string]func(*testing.T, string){
		"duplicate": func(t *testing.T, r string) {
			second := record()
			second["activity"].(map[string]any)["local_date"] = "2026-09-26"
			put(t, r, "times/2026-09/alice.jsonl", encoded(second)+"\n")
		},
		"extraActorFile": func(t *testing.T, r string) { put(t, r, "times/2026-08/bob.jsonl", encoded(record())+"\n") },
		"blank":          func(t *testing.T, r string) { put(t, r, "times/2026-08/alice.jsonl", encoded(record())+"\n\n") },
		"noNewline":      func(t *testing.T, r string) { put(t, r, "times/2026-08/alice.jsonl", encoded(record())) },
		"badIndex": func(t *testing.T, r string) {
			put(t, r, ".clockoli/tasks.json", `{"version":1,"storageLogin":"bob","tasks":{}}`)
		},
		"symlink": func(t *testing.T, r string) {
			if err := os.Symlink("alice.jsonl", filepath.Join(r, "times/2026-08/linked.jsonl")); err != nil {
				t.Fatal(err)
			}
		},
		"oversize": func(t *testing.T, r string) { put(t, r, "times/2026-08/alice.jsonl", strings.Repeat("x", 9<<20)) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			root := directory(t)
			indexedRecord(t, root, record())
			change(t, root)
			_, err := Load(root, true)
			if err == nil {
				t.Fatal("accepted invalid snapshot")
			}
			if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("leaky error: %v", err)
			}
		})
	}
}
