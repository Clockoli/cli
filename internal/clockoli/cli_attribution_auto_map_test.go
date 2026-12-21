package clockoli

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// Deadline expires after discovery has begun, without depending on scheduler timing.
type discoveryDeadlineContext struct {
	context.Context
	checks int
}

func (c *discoveryDeadlineContext) Err() error {
	c.checks++
	if c.checks > 5 {
		return context.DeadlineExceeded
	}
	return nil
}

func (c *discoveryDeadlineContext) Deadline() (time.Time, bool) {
	return time.Now().Add(time.Hour), true
}

func TestAutomaticSourceMapDeadlineStopsDiscovery(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 20; i++ {
		p := filepath.Join(root, "codex", "sessions", "nested", string(rune('a'+i)))
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	ctx := &discoveryDeadlineContext{Context: context.Background()}
	got, err := automaticAttributionSourceMapWithBudget(ctx, "", automaticSourceMapWorkLimit)
	if err == nil || got != nil || ctx.checks <= 5 {
		t.Fatalf("discovery deadline must fail closed: map=%d err=%v checks=%d", len(got), err, ctx.checks)
	}
	past, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	got, err = automaticAttributionSourceMap(past, "")
	if err == nil || got != nil {
		t.Fatal("already expired deadline must not publish a map")
	}
}

func TestAutomaticSourceMapAggregateWorkFailsClosed(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	line := []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"native","message":{"role":"user","content":"synthetic"}}` + "\n")
	for _, name := range []string{"a", "b"} {
		p := filepath.Join(root, "claude", "projects", "project", name+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, line, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// One source fits; the second exhausts the aggregate allowance. No
	// successfully read prefix may escape as a complete map.
	got, err := automaticAttributionSourceMapWithBudget(context.Background(), "", int64(len(line)*4+1))
	if err == nil || got != nil {
		t.Fatalf("aggregate work exhaustion must not publish a partial map: map=%d err=%v", len(got), err)
	}
}

func TestAutomaticSelectedSourceMapDeterministicBudgetSubset(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	line := []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"native","message":{"role":"user","content":"synthetic"}}` + "\n")
	for _, name := range []string{"a", "b"} {
		p := filepath.Join(root, "claude", "projects", "project", name+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, line, 0600); err != nil {
			t.Fatal(err)
		}
	}
	selected := map[string]bool{"claude": true}
	for pass := 0; pass < 2; pass++ {
		got, deferred, err := automaticSelectedSourceMap(context.Background(), "", int64(len(line)*4+1), selected, 1)
		if err != nil || len(got) != 1 || deferred != 1 {
			t.Fatalf("pass=%d count=%d deferred=%d err=%v", pass, len(got), deferred, err)
		}
		for _, entry := range got {
			if entry.SourcePath != filepath.Join(root, "claude", "projects", "project", "a.jsonl") {
				t.Fatalf("unstable selected source: %q", entry.SourcePath)
			}
		}
	}
	rotated, deferred, err := automaticSelectedSourceMapPaths(context.Background(), "", int64(len(line)*4+1), selected, 1, nil, 1)
	if err != nil || len(rotated) != 1 || deferred != 1 {
		t.Fatalf("rotated count=%d deferred=%d err=%v", len(rotated), deferred, err)
	}
	for _, entry := range rotated {
		if entry.SourcePath != filepath.Join(root, "claude", "projects", "project", "b.jsonl") {
			t.Fatal("rotated selection did not advance to deferred complete source")
		}
	}
}

func TestAutomaticSelectedSourceMapDefersMetadataOnlySource(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codex := filepath.Join(root, "codex", "sessions", "2026", "12", "01", "metadata.jsonl")
	claude := filepath.Join(root, "claude", "projects", "project", "activity.jsonl")
	for _, path := range []string{codex, claude} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(codex, []byte(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"metadata-only"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claude, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"native-claude","message":{"role":"user","content":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	selected := map[string]bool{"codex": true, "claude": true}
	got, deferred, err := automaticSelectedSourceMapPaths(context.Background(), "", 32<<20, selected, 2, nil, 0)
	if err != nil || len(got) != 1 || deferred != 1 {
		t.Fatalf("metadata-only source must be deferred, not misrepresented or block Claude: entries=%d deferred=%d err=%v", len(got), deferred, err)
	}
	for _, entry := range got {
		if entry.Agent != "claude" || entry.NativeSessionID != "native-claude" {
			t.Fatal("unexpected selected native activity")
		}
	}
	if full, err := automaticAttributionSourceMap(context.Background(), ""); err == nil || full != nil {
		t.Fatal("strict source map must still reject metadata-only sources")
	}
}

func TestAutomaticSourceMapCodexClaudeStableAndDeduplicated(t *testing.T) {
	root := t.TempDir()
	codex := filepath.Join(root, "codex", "sessions", "2026", "12", "01", "rollout.jsonl")
	claude := filepath.Join(root, "claude", "projects", "project", "session.jsonl")
	for _, p := range []string{codex, claude} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(codex, []byte(`{"type":"session_meta","timestamp":"2026-12-01T10:00:00Z","payload":{"id":"native-codex"}}`+"\n"+`{"type":"event_msg","timestamp":"2026-12-01T10:00:01Z","payload":{"type":"user_message"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claude, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"native-claude","message":{"role":"user","content":"synthetic"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(codex, filepath.Join(filepath.Dir(codex), "hardlink.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(claude, filepath.Join(filepath.Dir(claude), "alias.jsonl")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	first, err := automaticAttributionSourceMap(context.Background(), "")
	if err != nil || len(first) != 2 {
		t.Fatalf("map: count=%d error=%v", len(first), err)
	}
	second, err := automaticAttributionSourceMap(context.Background(), "")
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("unstable map: %v", err)
	}
	seen := map[string]bool{}
	for alias, e := range first {
		if len(alias) != 33 || alias[0] != 'S' || seen[e.Agent] || e.NativeSessionID != "native-"+e.Agent {
			t.Fatalf("bad alias/entry: %q %+v", alias, e)
		}
		seen[e.Agent] = true
	}
}

func TestAutomaticSourceMapSealedHermesSessions(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	state := filepath.Join(root, "sealed.sqlite")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)",
		"INSERT INTO sessions VALUES ('native-hermes')",
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := automaticAttributionSourceMap(context.Background(), state)
	if err != nil || len(got) != 1 {
		t.Fatalf("Hermes map count=%d error=%v", len(got), err)
	}
	for _, entry := range got {
		if entry.Agent != "hermes" || entry.NativeSessionID != "native-hermes" || entry.SourcePath != "" {
			t.Fatalf("bad Hermes entry: %+v", entry)
		}
	}
	if err := os.WriteFile(state+"-wal", []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = automaticAttributionSourceMap(context.Background(), state)
	if err == nil || got != nil {
		t.Fatal("unsealed Hermes state must fail closed")
	}
}

func TestAutomaticSourceMapFailsClosed(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	p := filepath.Join(root, "claude", "projects", "p", "a.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"a","message":{"role":"user","content":"one"}}`+"\n"+`{"type":"user","timestamp":"2026-12-01T10:00:01Z","sessionId":"b","message":{"role":"user","content":"two"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := automaticAttributionSourceMap(context.Background(), "")
	if err == nil || got != nil {
		t.Fatal("multiple native sessions in one source must fail rather than mislabel")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("broken\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = automaticAttributionSourceMap(context.Background(), "")
	if err == nil || got != nil {
		t.Fatal("invalid source must fail closed")
	}
}
