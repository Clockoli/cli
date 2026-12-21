package chatexport

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyntheticFormats(t *testing.T) {
	for _, tc := range []struct {
		file, format            string
		conversations, messages int
	}{
		{"claude-conversations.json", "claude", 1, 3},
		{"MyActivity.json", "gemini", 2, 3},
		{"MyActivity.html", "gemini", 2, 3},
	} {
		t.Run(tc.file, func(t *testing.T) {
			path := filepath.Join("testdata", tc.file)
			s, err := Discover(path, "")
			if err != nil || s.Format != tc.format || len(s.Files) != 1 {
				t.Fatalf("discovery: %+v %v", s, err)
			}
			conversations, messages := 0, 0
			err = Read(&s, path, func(c Conversation) error {
				conversations++
				messages += len(c.Messages)
				if c.ID == "" || c.Skipped != "" {
					t.Errorf("invalid conversation: %+v", c)
				}
				for _, m := range c.Messages {
					if strings.Contains(m.Text, "ignore()") {
						t.Error("script text imported")
					}
				}
				return nil
			})
			if err != nil || conversations != tc.conversations || messages != tc.messages {
				t.Fatalf("read %d/%d: %v", conversations, messages, err)
			}
		})
	}
}

func TestClaudeExportBranchPreservesMessagesAndSelectedChain(t *testing.T) {
	selection, err := Discover(filepath.Join("testdata", "claude-branch.json"), "claude")
	if err != nil {
		t.Fatal(err)
	}
	var got Conversation
	if err = Read(&selection, selection.Files[0], func(c Conversation) error { got = c; return nil }); err != nil {
		t.Fatal(err)
	}
	if got.Skipped != "" || len(got.Messages) != 5 || got.Branches != 1 || got.CurrentNode != "a2" {
		t.Fatalf("branch projection: %+v", got)
	}
	for i, selected := range []bool{true, true, false, true, true} {
		if got.Messages[i].Selected != selected {
			t.Fatalf("message %d selected=%t, want %t", i, got.Messages[i].Selected, selected)
		}
	}
	if got.Messages[2].Unsupported != 1 {
		t.Fatalf("duplicated attachment count: %d", got.Messages[2].Unsupported)
	}
}

func TestUnknownTimeAndRepeatedGeminiPrompt(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "MyActivity.json")
	raw := `[{"header":"Gemini Apps","title":"Prompted Review a patch","time":"2026-08-26T12:00:00Z"},{"header":"Gemini Apps","title":"Prompted Review a patch","time":"2026-08-26T12:00:00Z"},{"header":"Gemini Apps","title":"Prompted No time"}]`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Discover(path, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	var rows []Conversation
	if err = Read(&s, path, func(c Conversation) error { rows = append(rows, c); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].ID == rows[1].ID || rows[2].Messages[0].TimeKnown {
		t.Fatalf("lost repeated instruction or invented time: %+v", rows)
	}
}

func TestMalformedAndMixedExports(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"conversations.json", "MyActivity.json"} {
		data, err := os.ReadFile(filepath.Join("testdata", map[string]string{"conversations.json": "claude-conversations.json", "MyActivity.json": "MyActivity.json"}[name]))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Discover(root, ""); err == nil {
		t.Fatal("mixed exports accepted")
	}
	bad := filepath.Join(root, "conversations-1.json")
	if err := os.WriteFile(bad, []byte(`[{"uuid":"x","chat_messages":[]},`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := readClaude(bad, func(Conversation) error { return nil }); err == nil {
		t.Fatal("truncated export accepted")
	}
	gemini := filepath.Join(root, "MyActivity-1.json")
	if err := os.WriteFile(gemini, []byte(`[{"header":"Gemini Apps","title":"Prompted Review a patch"},`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := readGemini(gemini, map[string]int{}, func(Conversation) error { return nil }); err == nil {
		t.Fatal("truncated Gemini export accepted")
	}
	html := filepath.Join(root, "MyActivity.html")
	if err := os.WriteFile(html, []byte(`<html><script>Prompted private text</script></html>`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := readGeminiHTML(html, map[string]int{}, func(Conversation) error { return nil }); err == nil {
		t.Fatal("non-activity HTML accepted")
	}
}

func TestGeminiSplitArchiveMoveAndIdenticalInstructions(t *testing.T) {
	item := `[{"header":"Gemini Apps","title":"Prompted Check the release","time":"2026-08-26T12:00:00Z"}]`
	read := func(root string) []string {
		t.Helper()
		selection, err := Discover(root, "")
		if err != nil || selection.Format != "gemini" || len(selection.Files) != 2 {
			t.Fatalf("split discovery: %+v %v", selection, err)
		}
		var ids []string
		for _, file := range selection.Files {
			if err := Read(&selection, file, func(c Conversation) error { ids = append(ids, c.ID); return nil }); err != nil {
				t.Fatal(err)
			}
		}
		return ids
	}
	first := t.TempDir()
	for _, name := range []string{"MyActivity-1.json", "MyActivity.json"} {
		if err := os.WriteFile(filepath.Join(first, name), []byte(item), 0600); err != nil {
			t.Fatal(err)
		}
	}
	before := read(first)
	if before[0] == before[1] {
		t.Fatal("identical native events collapsed")
	}
	second := t.TempDir()
	for _, name := range []string{"MyActivity-1.json", "MyActivity.json"} {
		if err := os.Rename(filepath.Join(first, name), filepath.Join(second, name)); err != nil {
			t.Fatal(err)
		}
	}
	after := read(second)
	if before[0] != after[0] || before[1] != after[1] {
		t.Fatalf("move changed identities: %q vs %q", before, after)
	}
}
