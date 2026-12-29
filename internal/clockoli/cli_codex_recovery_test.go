package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCodexRecoveryInventorySelectsOnlyOnePhysicalCopy(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(name, root)
	}
	codex := filepath.Join(root, "codex")
	t.Setenv("CODEX_HOME", codex)
	sessions := filepath.Join(codex, "sessions")
	archived := filepath.Join(codex, "archived_sessions")
	for _, dir := range []string{sessions, archived} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	body := []byte(`{"timestamp":"2026-12-22T10:00:00Z","type":"session_meta","payload":{"id":"one-native-session"}}
{"timestamp":"2026-12-22T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"Review the change"}}
{"timestamp":"2026-12-22T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":13,"output_tokens":5}}}}
`)
	original := filepath.Join(sessions, "original.jsonl")
	alternate := filepath.Join(archived, "alternate.jsonl")
	for _, path := range []string{original, alternate} {
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	private := filepath.Join(root, "private")
	db := filepath.Join(private, "activity.sqlite")
	pass := func() string {
		t.Helper()
		var out, diag bytes.Buffer
		if code := runPersistentCollect([]string{"collect", "--harness", "codex", "--db", db}, &out, &diag); code != 0 {
			t.Fatalf("collection failed: %s", &diag)
		}
		var report collectionReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if report.State != "complete" || report.Summary.UsageEvents != 1 || report.Summary.Sessions != 1 {
			t.Fatalf("duplicated or missing resources: %+v", report.Summary)
		}
		inputs := map[string]committedMatchingInput{}
		if _, _, err := automaticCollectMatchingInputs(ctx, private, report, map[string]bool{"codex": true}, inputs); err != nil || len(inputs) != 1 {
			t.Fatalf("matching inventory selected %d physical files: %v", len(inputs), err)
		}
		for _, input := range inputs {
			if err := input.prefix.Verify(ctx); err != nil {
				t.Fatal(err)
			}
			return input.id
		}
		return ""
	}
	before := pass()
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if after := pass(); after != before {
		t.Fatal("the archived copy changed the logical source")
	}
	if after := pass(); after != before {
		t.Fatal("repeated collection changed the logical source")
	}
}
