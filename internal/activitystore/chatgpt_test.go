//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/chatgptimport"
)

func TestChatGPTImportIdentityAndNoResources(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, Options{ConfigDir: dir, DBPath: filepath.Join(dir, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := chatgptimport.Conversation{ID: "native-conversation", Title: "Draft", CurrentNode: "a", Messages: []chatgptimport.Message{{NodeID: "a", MessageID: "one", Role: "user", Text: "Prepare release notes", TimestampMS: 1700000000250, TimeKnown: true, Selected: true, Ordinal: 0}, {NodeID: "b", MessageID: "two", Role: "user", Text: "Prepare release notes", TimestampMS: 1700000000250, TimeKnown: true, Selected: false, Ordinal: -1}}}
	r, err := s.ImportChatGPTConversation(ctx, "personal", c, true)
	if err != nil || r.Added != 2 {
		t.Fatalf("dry run: %+v %v", r, err)
	}
	if sources, err := s.StoredSources(ctx, "chatgpt"); err != nil || len(sources) != 0 {
		t.Fatalf("dry run wrote source: %+v %v", sources, err)
	}
	r, err = s.ImportChatGPTConversation(ctx, "personal", c, false)
	if err != nil || r.Added != 2 {
		t.Fatalf("import: %+v %v", r, err)
	}
	r, err = s.ImportChatGPTConversation(ctx, "personal", c, false)
	if err != nil || r.Repeated != 2 || r.Added != 0 {
		t.Fatalf("repeat: %+v %v", r, err)
	}
	c.Title = "Renamed export"
	c.Messages = append(c.Messages, chatgptimport.Message{NodeID: "c", MessageID: "three", Role: "user", Text: "Continue", TimestampMS: 1700000001000, TimeKnown: true, Selected: true, Ordinal: 1})
	r, err = s.ImportChatGPTConversation(ctx, "personal", c, false)
	if err != nil || r.Added != 1 {
		t.Fatalf("append: %+v %v", r, err)
	}
	rows, err := s.ChatGPTMessages(ctx, "personal")
	if err != nil || len(rows) != 3 || rows[0].Title != "Renamed export" {
		t.Fatalf("stored: %+v %v", rows, err)
	}
	var usage int
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM usage_events`).Scan(&usage); err != nil || usage != 0 {
		t.Fatalf("fabricated usage: %d %v", usage, err)
	}
	if matched, e := s.ReconcileTime(ctx, 1700000000000, 1700000005000, 20); e != nil || matched.Processed != 0 || matched.Remaining != 0 {
		t.Fatalf("ChatGPT entered temporal matcher: %+v %v", matched, e)
	}
	var distinct int
	if err = s.db.QueryRowContext(ctx, `SELECT count(DISTINCT source_id) FROM observations`).Scan(&distinct); err != nil || distinct != 1 {
		t.Fatalf("source identity: %d %v", distinct, err)
	}
	window, unknown, e := s.ChatGPTMessagesWindow(ctx, "personal", 1700000000000, 1700000000500)
	if e != nil || unknown != 0 || len(window) != 1 || window[0].Text != "Prepare release notes" {
		t.Fatalf("window projection: %+v unknown=%d %v", window, unknown, e)
	}
	// Changing the selected branch keeps the original node but deselects it.
	c.CurrentNode = "b"
	c.Messages[0].Selected = false
	c.Messages[0].Ordinal = -1
	c.Messages[1].Selected = true
	c.Messages[1].Ordinal = 0
	c.Messages[2].Selected = false
	c.Messages[2].Ordinal = -1
	if _, err = s.ImportChatGPTConversation(ctx, "personal", c, false); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ChatGPTMessages(ctx, "personal")
	if err != nil {
		t.Fatal(err)
	}
	var selected int
	var manualEvidence string
	for _, m := range rows {
		if m.Selected {
			selected++
			manualEvidence = m.Evidence
			if m.Text != "Prepare release notes" || m.Ordinal != 0 {
				t.Fatalf("wrong branch: %+v", m)
			}
		}
	}
	if selected != 1 {
		t.Fatalf("selected count: %d", selected)
	}
	// A manual correction remains untouched when its native text changes.
	if _, err = s.db.ExecContext(ctx, `INSERT INTO manual_decisions(obs_id,task_id,action,updated_ms) VALUES(?,?,?,?)`, manualEvidence, s.ScopedID("manual-task", "release"), "confirm", 1); err != nil {
		t.Fatal(err)
	}
	c.Messages[1].Text = "Revised manual instruction"
	if _, err = s.ImportChatGPTConversation(ctx, "personal", c, false); err != nil {
		t.Fatal(err)
	}
	var manual int
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM manual_decisions WHERE obs_id=?`, manualEvidence).Scan(&manual); err != nil || manual != 1 {
		t.Fatalf("manual correction lost: %d %v", manual, err)
	}
}

func TestChatGPTImportInterruptedMetadataReplay(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, Options{ConfigDir: dir, DBPath: filepath.Join(dir, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	c := chatgptimport.Conversation{ID: "native", CurrentNode: "u", Messages: []chatgptimport.Message{{NodeID: "u", MessageID: "m", Role: "user", Text: "Implement a task", TimestampMS: 1700000000000, TimeKnown: true, Selected: true}}}
	if _, err = s.db.ExecContext(ctx, `CREATE TRIGGER reject_chatgpt BEFORE INSERT ON chatgpt_messages BEGIN SELECT RAISE(FAIL,'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ImportChatGPTConversation(ctx, "personal", c, false); err == nil {
		t.Fatal("interrupted metadata write succeeded")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenExistingWritable(ctx, Options{ConfigDir: dir, DBPath: filepath.Join(dir, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.db.ExecContext(ctx, `DROP TRIGGER reject_chatgpt`); err != nil {
		t.Fatal(err)
	}
	r, err := s.ImportChatGPTConversation(ctx, "personal", c, false)
	if err != nil || r.Added != 1 {
		t.Fatalf("restart recovery: %+v %v", r, err)
	}
	rows, err := s.ChatGPTMessages(ctx, "personal")
	if err != nil || len(rows) != 1 || rows[0].Text != "Implement a task" {
		t.Fatalf("recovered content: %+v %v", rows, err)
	}
}
