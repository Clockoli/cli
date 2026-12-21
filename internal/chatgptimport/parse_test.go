package chatgptimport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testConversation(nodes map[string]any, current any) map[string]any {
	return map[string]any{"id": "conversation-1", "title": "Documentation", "current_node": current, "mapping": nodes, "extra_field": true}
}
func testNode(id string, parent any, children []string, role string, stamp any, parts []any) map[string]any {
	var message any
	if role != "" {
		message = map[string]any{"id": "message-" + id, "author": map[string]any{"role": role}, "create_time": stamp, "content": map[string]any{"parts": parts}, "metadata": map[string]any{"unknown": true}}
	}
	return map[string]any{"id": id, "parent": parent, "children": children, "message": message}
}
func parseFixture(t *testing.T, items ...any) ([]Conversation, error) {
	t.Helper()
	raw, _ := json.Marshal(items)
	path := filepath.Join(t.TempDir(), "conversations.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var out []Conversation
	err := Read(path, func(c Conversation) error { out = append(out, c); return nil })
	return out, err
}

func TestBranchOrderPartsAndUnknownTimes(t *testing.T) {
	nodes := map[string]any{
		"root": testNode("root", nil, []string{"u", "side"}, "", nil, nil),
		"u":    testNode("u", "root", []string{"a"}, "user", 1700000000.25, []any{"Prepare", map[string]any{"type": "text", "text": "the guide"}, map[string]any{"type": "image", "asset_pointer": "opaque"}}),
		"a":    testNode("a", "u", []string{"next"}, "assistant", 1700000000.25, []any{"Draft"}),
		"next": testNode("next", "a", nil, "user", nil, []any{"Continue"}),
		"side": testNode("side", "root", nil, "user", 1700000000.25, []any{"Unselected"}),
	}
	out, err := parseFixture(t, testConversation(nodes, "next"), map[string]any{"conversation_id": "conversation-2", "mapping": map[string]any{"root": testNode("root", nil, nil, "user", 1.0, []any{"Separate"})}})
	if err != nil || len(out) != 2 {
		t.Fatalf("parse: %+v %v", out, err)
	}
	a := out[0]
	if a.Branches != 1 || len(a.Messages) != 4 || a.Messages[0].NodeID != "u" || a.Messages[0].Text != "Prepare\nthe guide" || a.Messages[0].TimestampMS != 1700000000250 || a.Messages[0].Unsupported != 1 || a.Messages[1].NodeID != "a" || a.Messages[2].NodeID != "next" || a.Messages[2].TimeKnown || a.Messages[3].Selected || a.Messages[3].NodeID != "side" {
		t.Fatalf("branch projection: %+v", a)
	}
}

func TestAmbiguousCycleMissingParentAndIncompatibleNode(t *testing.T) {
	base := map[string]any{"root": testNode("root", nil, []string{"a", "b"}, "", nil, nil), "a": testNode("a", "root", nil, "user", 1.0, []any{"A"}), "b": testNode("b", "root", nil, "user", 2.0, []any{"B"})}
	out, err := parseFixture(t, testConversation(base, nil))
	if err != nil || len(out) != 1 || !strings.Contains(out[0].Skipped, "ambiguous") {
		t.Fatalf("ambiguous: %+v %v", out, err)
	}
	for name, nodes := range map[string]map[string]any{
		"missing":  {"a": testNode("a", "missing", nil, "user", 1.0, []any{"A"})},
		"cycle":    {"a": testNode("a", "b", []string{"b"}, "user", 1.0, []any{"A"}), "b": testNode("b", "a", []string{"a"}, "user", 1.0, []any{"B"})},
		"identity": {"a": testNode("wrong", nil, nil, "user", 1.0, []any{"A"})},
	} {
		if _, err := parseFixture(t, testConversation(nodes, "a")); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestRegeneratedAssistantAndUniquePath(t *testing.T) {
	nodes := map[string]any{"u": testNode("u", nil, []string{"old", "new"}, "user", 1700000000.0, []any{"Write a summary"}), "old": testNode("old", "u", nil, "assistant", 1700000001.0, []any{"First draft"}), "new": testNode("new", "u", nil, "assistant", 1700000002.0, []any{"Regenerated draft"})}
	out, err := parseFixture(t, testConversation(nodes, "new"))
	if err != nil || len(out) != 1 || len(out[0].Messages) != 3 || out[0].Messages[0].Role != "user" || out[0].Messages[1].NodeID != "new" || out[0].Messages[2].Selected {
		t.Fatalf("regeneration: %+v %v", out, err)
	}
	delete(nodes, "old")
	nodes["u"].(map[string]any)["children"] = []string{"new"}
	out, err = parseFixture(t, testConversation(nodes, nil))
	if err != nil || len(out) != 1 || out[0].CurrentNode != "new" {
		t.Fatalf("unique path: %+v %v", out, err)
	}
}

func TestFilesAndCorruptJSON(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"conversations.json", "conversations-1.json", "conversations_002.json", "settings.json", "user.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("[]"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := Files(dir)
	if err != nil || len(files) != 3 {
		t.Fatalf("files %v %v", files, err)
	}
	path := filepath.Join(dir, "conversations.json")
	if err := os.WriteFile(path, []byte("[{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Read(path, func(Conversation) error { return nil }); err == nil {
		t.Fatal("truncated archive accepted")
	}
}

func TestLargeStream(t *testing.T) {
	item := testConversation(map[string]any{"u": testNode("u", nil, nil, "user", 1700000000.0, []any{"Work"})}, "u")
	dir := t.TempDir()
	path := filepath.Join(dir, "conversations.json")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("["); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5000; i++ {
		item["id"] = i
		raw, _ := json.Marshal(item)
		if i > 0 {
			f.WriteString(",")
		}
		if _, err = f.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	f.WriteString("]")
	f.Close()
	count := 0
	if err := Read(path, func(Conversation) error { count++; return nil }); err == nil {
		t.Fatal("numeric conversation ID accepted")
	}
	// String IDs across a large archive exercise bounded, streaming decode.
	f, err = os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("[")
	for i := 0; i < 5000; i++ {
		item["id"] = strings.Repeat("x", 20) + string(rune(0x4000+i))
		raw, _ := json.Marshal(item)
		if i > 0 {
			f.WriteString(",")
		}
		f.Write(raw)
	}
	f.WriteString("]")
	f.Close()
	if err := Read(path, func(Conversation) error { count++; return nil }); err != nil || count != 5000 {
		t.Fatalf("large stream: %d %v", count, err)
	}
}
