package clockolitime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCompleteIndexMatchesMonthlyProjection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, string)
		valid  bool
	}{
		{"missing index", func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, ".clockoli/tasks.json")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"missing month", func(t *testing.T, root string) {
			if err := os.RemoveAll(filepath.Join(root, "times")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"extra monthly record", func(t *testing.T, root string) { index(t, root, map[string]any{}) }, false},
		{"wrong total", func(t *testing.T, root string) {
			index(t, root, map[string]any{"https://github.com/acme/foo/issues/123": summary([]string{id}, 5221)})
		}, false},
		{"wrong identity", func(t *testing.T, root string) {
			index(t, root, map[string]any{"https://example.com/other": summary([]string{id}, 5220)})
		}, false},
		{"matching", func(*testing.T, string) {}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := directory(t)
			indexedRecord(t, root, record())
			tc.change(t, root)
			_, err := Load(root, true)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
		})
	}
}

func TestIndexExcludesRunningAndAcceptsBareIdentity(t *testing.T) {
	root := directory(t)
	r := record()
	item := r["work_item"].(map[string]any)
	item["kind"] = "url"
	item["id"] = "url:acme/example-project/fix-last-block"
	item["url"] = "acme/example-project/fix-last-block"
	indexedRecord(t, root, r)
	running := record()
	running["id"] = "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	a := running["activity"].(map[string]any)
	a["state"] = "running"
	a["ended_at"] = nil
	put(t, root, "active/alice.json", encoded(running)+"\n")
	got, err := Load(root, true)
	if err != nil || got.RunningExcluded != 1 || len(got.Entries) != 1 {
		t.Fatalf("running should be excluded: %+v %v", got, err)
	}
	index(t, root, map[string]any{
		"acme/example-project/fix-last-block":    summary([]string{id}, 5220),
		"https://github.com/acme/foo/issues/123": summary([]string{running["id"].(string)}, 5220),
	})
	if _, err := Load(root, true); err == nil {
		t.Fatal("running record accepted in completed index")
	}
}

func TestIndexRejectsCrossTaskDuplicateIDs(t *testing.T) {
	root := directory(t)
	indexedRecord(t, root, record())
	index(t, root, map[string]any{
		"https://github.com/acme/foo/issues/123": summary([]string{id}, 5220),
		"https://example.com/other":              summary([]string{id}, 5220),
	})
	if _, err := Load(root, true); err == nil {
		t.Fatal("duplicate indexed record ID")
	}
}

func TestIndexTotalsFloorEachCompletedSession(t *testing.T) {
	root := directory(t)
	first := record()
	second := record()
	secondID := "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	second["id"] = secondID
	activity := second["activity"].(map[string]any)
	activity["started_at"] = "2026-08-26T10:00:00.000Z"
	activity["ended_at"] = "2026-08-26T10:00:00.900Z"
	put(t, root, "times/2026-08/alice.jsonl", encoded(second)+"\n"+encoded(first)+"\n")
	identity := "https://github.com/acme/foo/issues/123"
	index(t, root, map[string]any{identity: summary([]string{id, secondID}, 5220)})
	if _, err := Load(root, true); err != nil {
		t.Fatalf("per-session floored duration rejected: %v", err)
	}
	index(t, root, map[string]any{identity: summary([]string{id, secondID}, 5221)})
	if _, err := Load(root, true); err == nil {
		t.Fatal("rounded-up aggregate accepted")
	}
}
