package activitystore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/chatexport"
	"github.com/Clockoli/cli/internal/chatgptimport"
)

func TestSharedChatExportStoreIsolationAndReplay(t *testing.T) {
	ctx := context.Background()
	s, _, _ := fixture(t)
	for _, tc := range []struct{ format, file string }{{"claude", "claude-conversations.json"}, {"gemini", "MyActivity.json"}} {
		path := filepath.Join("..", "chatexport", "testdata", tc.file)
		selection, err := chatexport.Discover(path, "")
		if err != nil || selection.Format != tc.format {
			t.Fatalf("discover %s: %+v %v", path, selection, err)
		}
		var conversations []chatexport.Conversation
		if err = chatexport.Read(&selection, path, func(c chatexport.Conversation) error { conversations = append(conversations, c); return nil }); err != nil {
			t.Fatal(err)
		}
		for _, account := range []string{"personal", "work"} {
			for _, c := range conversations {
				first, err := s.ImportChatConversation(ctx, tc.format, account, c, false)
				if err != nil || first.Added != len(c.Messages) {
					t.Fatalf("first %s %s: %+v %v", tc.format, account, first, err)
				}
				again, err := s.ImportChatConversation(ctx, tc.format, account, c, false)
				if err != nil || again.Repeated != len(c.Messages) || again.Added != 0 {
					t.Fatalf("repeat %s %s: %+v %v", tc.format, account, again, err)
				}
			}
			stored, err := s.ChatMessages(ctx, tc.format, account)
			if err != nil || len(stored) == 0 {
				t.Fatalf("stored %s %s: %d %v", tc.format, account, len(stored), err)
			}
			start := time.Date(2026, 8, 26, 0, 0, 0, 0, time.UTC)
			window, _, err := s.ChatMessagesWindow(ctx, tc.format, account, start.UnixMilli(), start.Add(24*time.Hour).UnixMilli())
			if err != nil || len(window) == 0 {
				t.Fatalf("window %s %s: %d %v", tc.format, account, len(window), err)
			}
		}
		stored, err := s.ChatMessages(ctx, tc.format, "personal")
		if err != nil {
			t.Fatal(err)
		}
		var manualEvidence string
		for _, m := range stored {
			if m.Role == "user" {
				manualEvidence = m.Evidence
				break
			}
		}
		if manualEvidence == "" {
			t.Fatal("user instruction absent")
		}
		if _, err = s.db.ExecContext(ctx, `INSERT INTO manual_decisions(obs_id,task_id,action,updated_ms) VALUES(?,?,?,?)`, manualEvidence, s.ScopedID("manual-task", tc.format), "confirm", 1); err != nil {
			t.Fatal(err)
		}
		changed := conversations[0]
		changed.Messages = append([]chatexport.Message(nil), changed.Messages...)
		for i := range changed.Messages {
			if changed.Messages[i].Role == "user" {
				changed.Messages[i].Text += " revised"
				break
			}
		}
		if _, err = s.ImportChatConversation(ctx, tc.format, "personal", changed, false); err != nil {
			t.Fatal(err)
		}
		var manual int
		if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM manual_decisions WHERE obs_id=?`, manualEvidence).Scan(&manual); err != nil || manual != 1 {
			t.Fatalf("%s manual decision lost: %d %v", tc.format, manual, err)
		}
	}
	claude, err := s.ChatMessages(ctx, "claude", "personal")
	if err != nil {
		t.Fatal(err)
	}
	gemini, err := s.ChatMessages(ctx, "gemini", "personal")
	if err != nil {
		t.Fatal(err)
	}
	if claude[0].Evidence == gemini[0].Evidence {
		t.Fatal("service identities collided")
	}
	// A new adapter only registers a format reader; shared storage and
	// matching do not require another service-specific table or path.
	future := chatgptimport.Conversation{ID: "future-native", Messages: []chatgptimport.Message{{NodeID: "n", MessageID: "m", Role: "user", Text: "Review a patch", TimestampMS: 1787745600000, TimeKnown: true, Selected: true}}}
	if _, err := s.ImportChatConversation(ctx, "future-format", "personal", future, false); err != nil {
		t.Fatal(err)
	}
	if rows, _, err := s.ChatMessagesWindow(ctx, "future-format", "personal", 1787740000000, 1787840000000); err != nil || len(rows) != 1 {
		t.Fatalf("new adapter storage: %+v %v", rows, err)
	}
	summary, err := s.Summary(ctx)
	if err != nil || summary.UsageEvents != 0 {
		t.Fatalf("export invented resources: %+v %v", summary, err)
	}
	if matched, err := s.ReconcileTime(ctx, 1787740000000, 1787840000000, 20); err != nil || matched.Processed != 0 {
		t.Fatalf("export entered time matcher: %+v %v", matched, err)
	}
}

func TestSharedChatExportInterruptedReplay(t *testing.T) {
	for _, format := range []string{"claude", "gemini"} {
		t.Run(format, func(t *testing.T) {
			ctx := context.Background()
			s, options, _ := fixture(t)
			c := chatgptimport.Conversation{ID: "native", CurrentNode: "u", Messages: []chatgptimport.Message{{NodeID: "u", MessageID: "m", Role: "user", Text: "Review a patch", TimestampMS: 1787745600000, TimeKnown: true, Selected: true}}}
			if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_chat_export BEFORE INSERT ON chat_messages BEGIN SELECT RAISE(FAIL,'interrupted'); END`); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ImportChatConversation(ctx, format, "personal", c, false); err == nil {
				t.Fatal("interrupted write succeeded")
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := OpenExistingWritable(ctx, options)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if _, err = s.db.ExecContext(ctx, `DROP TRIGGER reject_chat_export`); err != nil {
				t.Fatal(err)
			}
			r, err := s.ImportChatConversation(ctx, format, "personal", c, false)
			if err != nil || r.Added != 1 {
				t.Fatalf("replay: %+v %v", r, err)
			}
			rows, err := s.ChatMessages(ctx, format, "personal")
			if err != nil || len(rows) != 1 || rows[0].Text != c.Messages[0].Text {
				t.Fatalf("recovered: %+v %v", rows, err)
			}
		})
	}
}

func TestChatExportMigrationPreservesChatGPTIdentity(t *testing.T) {
	ctx := context.Background()
	s, options, _ := fixture(t)
	c := chatgptimport.Conversation{ID: "native-chat", Title: "Release", CurrentNode: "u", Messages: []chatgptimport.Message{{NodeID: "u", MessageID: "m", Role: "user", Text: "Write release notes", TimestampMS: 1787745600000, TimeKnown: true, Selected: true}}}
	if _, err := s.ImportChatGPTConversation(ctx, "personal", c, false); err != nil {
		t.Fatal(err)
	}
	before, err := s.ChatGPTMessages(ctx, "personal")
	if err != nil || len(before) != 1 {
		t.Fatalf("before: %+v %v", before, err)
	}
	// Recreate the v34 table names within this isolated test database.
	_, err = s.db.ExecContext(ctx, `DROP INDEX idx_chat_account_format;
 ALTER TABLE chat_messages RENAME TO chatgpt_messages;
 ALTER TABLE chat_conversations RENAME TO chatgpt_conversations;
 ALTER TABLE chatgpt_conversations DROP COLUMN format;
 PRAGMA user_version=34`)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	after, err := s.ChatGPTMessages(ctx, "personal")
	if err != nil || len(after) != 1 || after[0].Evidence != before[0].Evidence || after[0].Text != before[0].Text {
		t.Fatalf("migration changed ChatGPT evidence: %+v %v", after, err)
	}
	r, err := s.ImportChatGPTConversation(ctx, "personal", c, false)
	if err != nil || r.Repeated != 1 || r.Added != 0 {
		t.Fatalf("migration caused reimport: %+v %v", r, err)
	}
}
