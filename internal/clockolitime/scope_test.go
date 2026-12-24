package clockolitime

import "testing"

func TestPartialScopeAndGenericURL(t *testing.T) {
	root := t.TempDir()
	r := record()
	item := r["work_item"].(map[string]any)
	item["kind"] = "url"
	item["id"] = "url:https://example.com/work?key=1"
	item["url"] = "https://example.com/work?key=1"
	p := put(t, root, "scope.jsonl", encoded(r)+"\n")
	got, err := Load(p, false)
	if err != nil || len(got.Entries) != 1 || got.Entries[0].Repository != "" || got.ActorID != "github:42" {
		t.Fatalf("generic: %+v %v", got, err)
	}
	other := record()
	other["id"] = "01K3X7Q8N8F4J7R2JQZ5AKP1ME"
	other["actor"].(map[string]any)["name"] = "bob"
	put(t, root, "scope.jsonl", encoded(r)+"\n"+encoded(other)+"\n")
	if _, err := Load(p, false); err == nil {
		t.Fatal("mixed partial actor accepted")
	}
	put(t, root, "scope.jsonl", "")
	if _, err := Load(p, false); err == nil {
		t.Fatal("empty partial actor scope accepted")
	}
}

func TestZeroMillisecondTimestamp(t *testing.T) {
	r := record()
	a := r["activity"].(map[string]any)
	a["started_at"] = "2026-08-26T08:15:00.000Z"
	a["ended_at"] = "2026-08-26T09:42:00.000Z"
	r["created_at"] = a["started_at"]
	r["updated_at"] = a["ended_at"]
	p := put(t, t.TempDir(), "scope.jsonl", encoded(r)+"\n")
	s, err := Load(p, false)
	if err != nil || s.Entries[0].StartMS != 1787732100000 {
		t.Fatalf("zero milliseconds rejected: %+v %v", s, err)
	}
}
