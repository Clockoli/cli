package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestMixedMapDoesNotEraseCollectedClaudeObservations(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "claude", "projects", "p", "source.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data := `{"type":"user","timestamp":"2026-01-01T00:00:00Z","sessionId":"a","message":{"role":"user"}}` + "\n" +
		`{"type":"progress","sessionId":"b"}` + "\n" +
		`{"type":"progress","sessionId":"a"}` + "\n" +
		`{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","sessionId":"a","message":{"id":"synthetic","role":"assistant","usage":{"output_tokens":5}}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	db := filepath.Join(root, "private", "activity.db")
	collect := func() collectionReport {
		t.Helper()
		var out, diag bytes.Buffer
		if code := Run([]string{"collect", "--harness", "claude", "--db", db}, &out, &diag); code != 0 {
			t.Fatalf("collect exit %d: %s", code, diag.String())
		}
		var report collectionReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	before := collect()
	if before.Summary == nil || before.Summary.Observations == 0 || before.Summary.UsageEvents == 0 {
		t.Fatalf("fixture lacks collected evidence: %+v", before)
	}
	allowed := map[string]bool{"claude\x00" + path: true}
	mapped, deferred, err := automaticSelectedSourceMapCursorProgress(context.Background(), "", 32<<20, map[string]bool{"claude": true}, 1, allowed, 0, nil, filepath.Join(root, "progress"))
	if err != nil || len(mapped) != 0 || deferred != 1 {
		t.Fatalf("mixed map: %+v %d %v", mapped, deferred, err)
	}
	after := collect()
	if after.Summary == nil || after.Summary.Observations != before.Summary.Observations || after.Summary.UsageEvents != before.Summary.UsageEvents {
		t.Fatalf("map discarded collector evidence: before=%+v after=%+v", before.Summary, after.Summary)
	}
}
