package ai

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func localClaudeFixture(t *testing.T, data string) LocalActivitySource {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic-private-name.jsonl")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
}

func TestLocalClaudeStreamingUsageRolesAndPrivacy(t *testing.T) {
	private := "private-prompt-token-xyz"
	lines := []string{
		`{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"session-a","cwd":"/private/project","message":{"role":"user","content":"` + private + `"}}`,
		`{"type":"assistant","timestamp":"2026-11-25T10:00:01Z","sessionId":"session-a","message":{"id":"msg-1","role":"assistant","content":[{"type":"tool_use","input":{"password":"` + private + `"}}],"usage":{"input_tokens":10,"cache_creation_input_tokens":4,"cache_read_input_tokens":3,"output_tokens":2}}}`,
		`{"type":"assistant","timestamp":"2026-11-25T10:00:02Z","sessionId":"session-a","message":{"id":"msg-1","role":"assistant","usage":{"input_tokens":10,"cache_creation_input_tokens":4,"cache_read_input_tokens":3,"output_tokens":8,"output_tokens_details":{"thinking_tokens":3}}}}`,
		`{"type":"tool","timestamp":"2026-11-25T10:00:03Z","sessionId":"session-a","message":{"role":"tool","content":"` + private + `"}}`,
		`{"type":"progress","timestamp":"2026-11-25T10:00:04Z","sessionId":"session-a","message":{"id":"msg-2","role":"assistant","usage":{"input_tokens":999}}}`,
	}
	source := localClaudeFixture(t, strings.Join(lines, "\n")+"\n")
	got, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || got.Partial || got.Reset || len(got.Records) != 4 {
		t.Fatalf("initial metadata read: records=%d partial=%v reset=%v err=%v", len(got.Records), got.Partial, got.Reset, err)
	}
	if got.Records[0].Role != "user" || got.Records[0].Kind != "message" || got.Records[0].TurnID != "" || got.Records[0].SessionID != "session-a" || got.Records[0].Timestamp.IsZero() {
		t.Fatal("user metadata or boundary mismatch")
	}
	for _, record := range got.Records[1:3] {
		if record.Kind != "message" || record.Role != "assistant" || record.NativeKey != "msg-1" || record.TurnID != "" || record.Usage == nil || record.Usage.Semantics != "cumulative" {
			t.Fatal("assistant message snapshot identity mismatch")
		}
	}
	first, second := got.Records[1].Usage, got.Records[2].Usage
	if first.Input == nil || *first.Input != 14 || first.CachedInput == nil || *first.CachedInput != 3 || first.Output == nil || *first.Output != 2 || second.Output == nil || *second.Output != 8 || second.Input == nil || *second.Input != 14 || first.Reasoning != nil || second.Reasoning == nil || *second.Reasoning != 3 {
		t.Fatal("message snapshot usage mismatch")
	}
	if got.Records[3].Role != "tool" || got.Records[3].Usage != nil || got.Records[0].Offset != 0 || got.Records[1].Offset != int64(len(lines[0])+1) || got.Records[2].Offset <= got.Records[1].Offset {
		t.Fatal("tool role or byte-offset identity mismatch")
	}
	encoded, err := json.Marshal(struct {
		Source LocalActivitySource `json:"source"`
		Read   LocalActivityRead   `json:"read"`
	}{source, got})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{private, "/private/project", source.Path, "password"} {
		if strings.Contains(string(encoded), text) {
			t.Fatal("private transcript metadata leaked")
		}
	}
	again, err := ReadLocalClaudeSource(context.Background(), source, got.Cursor)
	if err != nil || len(again.Records) != 0 || again.Cursor != got.Cursor {
		t.Fatal("unchanged cursor replayed records")
	}
}

func TestLocalClaudeLargeCompleteUserLineResumesWithoutContent(t *testing.T) {
	const lineSize = 11666054
	const secret = "synthetic-private-large-user-content"
	prefix := `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"s"}` + "\n"
	start := `{"type":"user","timestamp":"2026-11-25T10:00:01Z","sessionId":"s","message":{"role":"user","content":[{"type":"text","text":"` + secret
	end := `"}]}}` + "\n"
	line := start + strings.Repeat("x", lineSize-len(start)-len(end)) + end
	if len(line) != lineSize {
		t.Fatal("synthetic line has wrong size")
	}
	source := localClaudeFixture(t, prefix+line)
	first, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || first.Partial || len(first.Records) != 2 || first.Records[1].Role != "user" || first.Records[1].Offset != int64(len(prefix)) || first.Cursor.Offset != int64(len(prefix)+lineSize) {
		t.Fatalf("large line failed: count=%d partial=%v offset=%d err=%v", len(first.Records), first.Partial, first.Cursor.Offset, err)
	}
	encoded, err := json.Marshal(first)
	if err != nil || strings.Contains(string(encoded), secret) || strings.Contains(string(encoded), source.Path) || len(encoded) > 4096 {
		t.Fatal("large content was retained in read result")
	}
	appendLine := `{"type":"assistant","timestamp":"2026-11-25T10:00:02Z","message":{"id":"next"}}` + "\n"
	fh, err := os.OpenFile(source.Path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString(appendLine)
	if closeErr := fh.Close(); err != nil || closeErr != nil {
		t.Fatal("synthetic append failed")
	}
	second, err := ReadLocalClaudeSource(context.Background(), source, first.Cursor)
	if err != nil || second.Partial || len(second.Records) != 1 || second.Records[0].SessionID != "s" || second.Records[0].Offset != first.Cursor.Offset || second.Cursor.Offset != first.Cursor.Offset+int64(len(appendLine)) {
		t.Fatalf("large prefix did not resume: count=%d partial=%v offset=%d err=%v", len(second.Records), second.Partial, second.Cursor.Offset, err)
	}
}

func TestLocalClaudeRejectsMalformedLargeLineWithoutSkipping(t *testing.T) {
	prefix := `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"s"}` + "\n"
	start := `{"type":"user","timestamp":"2026-11-25T10:00:01Z","sessionId":"s","message":{"content":"`
	// Complete newline-terminated line within Claude's cap, but missing the JSON string terminator.
	malformed := start + strings.Repeat("x", maxTranscriptLineSize-len(start)) + "\n"
	source := localClaudeFixture(t, prefix+malformed+prefix)
	read, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLCallback) || !read.Partial || len(read.Records) != 1 || read.Cursor.Offset != int64(len(prefix)) || strings.Contains(err.Error(), source.Path) {
		t.Fatalf("malformed large line crossed gap: count=%d partial=%v offset=%d err=%v", len(read.Records), read.Partial, read.Cursor.Offset, err)
	}
}

func TestLocalClaudeRejectsLineAboveClaudeLimitWithoutSkipping(t *testing.T) {
	prefix := `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"s"}` + "\n"
	start := `{"type":"user","timestamp":"2026-11-25T10:00:01Z","sessionId":"s","message":{"role":"user","content":"`
	end := `"}}` + "\n"
	line := start + strings.Repeat("x", maxClaudeTranscriptLineSize+1-len(start)-len(end)) + end
	source := localClaudeFixture(t, prefix+line+prefix)
	first, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLLineTooLong) || !first.Partial || len(first.Records) != 1 || first.Cursor.Offset != int64(len(prefix)) || strings.Contains(err.Error(), source.Path) {
		t.Fatalf("oversized line not blocked: count=%d partial=%v offset=%d err=%v", len(first.Records), first.Partial, first.Cursor.Offset, err)
	}
	retry, err := ReadLocalClaudeSource(context.Background(), source, first.Cursor)
	if !errors.Is(err, ErrClockoliJSONLLineTooLong) || !retry.Partial || len(retry.Records) != 0 || retry.Cursor.Offset != first.Cursor.Offset {
		t.Fatalf("oversized retry skipped gap: count=%d partial=%v offset=%d err=%v", len(retry.Records), retry.Partial, retry.Cursor.Offset, err)
	}
}

func TestLocalClaudeResumedSessionAndLateUsageOnlyAppend(t *testing.T) {
	first := localClaudeFixture(t, `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"resumed","message":{"role":"user"}}`+"\n")
	second := localClaudeFixture(t, `{"type":"assistant","timestamp":"2026-11-25T11:00:00Z","sessionId":"resumed","message":{"id":"msg-late","usage":{"output_tokens":5}}}`+"\n")
	one, err := ReadLocalClaudeSource(context.Background(), first, ClockoliJSONLCursor{})
	if err != nil || len(one.Records) != 1 {
		t.Fatal("first resumed segment missing")
	}
	two, err := ReadLocalClaudeSource(context.Background(), second, ClockoliJSONLCursor{})
	if err != nil || len(two.Records) != 1 || two.Records[0].SessionID != one.Records[0].SessionID || two.Records[0].NativeKey != "msg-late" || two.Records[0].Usage == nil || two.Records[0].Usage.Input != nil || two.Records[0].Usage.CachedInput != nil || *two.Records[0].Usage.Output != 5 {
		t.Fatal("resumed usage-only assistant lost or unknown counters fabricated")
	}
	fh, err := os.OpenFile(first.Path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString(`{"type":"assistant","timestamp":"2026-11-25T11:00:01Z","sessionId":"resumed","message":{"id":"msg-late","usage":{"output_tokens":9}}}` + "\n")
	if closeErr := fh.Close(); err != nil || closeErr != nil {
		t.Fatal("append failed")
	}
	late, err := ReadLocalClaudeSource(context.Background(), first, one.Cursor)
	if err != nil || len(late.Records) != 1 || late.Records[0].Offset != one.Cursor.Offset || late.Records[0].NativeKey != two.Records[0].NativeKey || *late.Records[0].Usage.Output != 9 {
		t.Fatal("late snapshot append lost")
	}
}

func TestLocalClaudeIncompleteMalformedAndReset(t *testing.T) {
	prefix := `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"s","message":{"role":"user"}}` + "\n"
	bad := `{"type":"assistant","timestamp":"2026-11-25T10:00:01Z","sessionId":"s","message":{"usage":{"input_tokens":-1}}}` + "\n"
	source := localClaudeFixture(t, prefix+bad+`{"type":"user","timestamp":"2026-11-25T10:00:02Z","sessionId":"s"}`+"\n")
	got, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLCallback) || !got.Partial || len(got.Records) != 1 || got.Cursor.Offset != int64(len(prefix)) || strings.Contains(err.Error(), source.Path) {
		t.Fatal("invalid counter failed to block prefix safely")
	}
	retry, err := ReadLocalClaudeSource(context.Background(), source, got.Cursor)
	if !errors.Is(err, ErrClockoliJSONLCallback) || len(retry.Records) != 0 || retry.Cursor.Offset != got.Cursor.Offset || !retry.Partial {
		t.Fatal("gap was skipped on retry")
	}
	if err := os.WriteFile(source.Path, []byte(prefix+`{"type":"assistant","timestamp":"2026-11-25T10:00:03Z","sessionId":"s","message":{"id":"m","usage":{"output_tokens":1}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	reset, err := ReadLocalClaudeSource(context.Background(), source, got.Cursor)
	if err != nil || !reset.Reset || !reset.Partial || len(reset.Records) != 1 || reset.Cursor.Offset != int64(len(prefix)) {
		t.Fatal("rewrite/incomplete tail not handled")
	}
	fh, err := os.OpenFile(source.Path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString("\n")
	if closeErr := fh.Close(); err != nil || closeErr != nil {
		t.Fatal("complete tail failed")
	}
	finished, err := ReadLocalClaudeSource(context.Background(), source, reset.Cursor)
	if err != nil || finished.Partial || len(finished.Records) != 1 || finished.Records[0].Offset != reset.Cursor.Offset {
		t.Fatal("tail completion not resumed")
	}
	if err := os.WriteFile(source.Path, []byte(prefix+"not-json-private-prompt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	malformed, err := ReadLocalClaudeSource(context.Background(), source, finished.Cursor)
	if !errors.Is(err, ErrClockoliJSONLCallback) || !malformed.Reset || !malformed.Partial || len(malformed.Records) != 1 || strings.Contains(err.Error(), "private") {
		t.Fatal("malformed complete line not retryable after reset")
	}
}

func TestLocalClaudeBudgetKeepsMixedLineAtomicAndResumable(t *testing.T) {
	firstLine := `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"s","message":{"role":"user"}}`
	mixed := `{"type":"user","timestamp":"2026-11-25T10:00:01Z","sessionId":"s","message":{"role":"user","content":[{"type":"text","text":"private-secret"},{"type":"tool_result","content":"private-secret"}]}}`
	source := localClaudeFixture(t, firstLine+"\n"+mixed+"\n"+mixed+"\n")
	budget := clockoliJSONLBudget{Records: 3, Bytes: 1024}
	reader := func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithBudget(ctx, path, cursor, onLine, clockoliJSONLBudget{Records: 10, Bytes: budget.Bytes})
	}
	first, err := readLocalClaudeSourceWithReaderAndBudget(context.Background(), source, ClockoliJSONLCursor{}, reader, budget)
	if !errors.Is(err, ErrClockoliJSONLBudget) || !first.Partial || len(first.Records) != 3 || first.Cursor.Offset != int64(len(firstLine)+len(mixed)+2) || first.Records[1].Role != "user" || first.Records[2].Role != "tool" {
		t.Fatalf("first batch: %+v %v", first, err)
	}
	if strings.Contains(err.Error(), source.Path) || strings.Contains(err.Error(), "private-secret") {
		t.Fatal("private data in budget error")
	}
	second, err := readLocalClaudeSourceWithReaderAndBudget(context.Background(), source, first.Cursor, reader, budget)
	if err != nil || second.Partial || len(second.Records) != 2 || second.Records[0].Offset != first.Cursor.Offset || second.Records[1].Offset != first.Cursor.Offset {
		t.Fatalf("retry skipped or duplicated mixed line: %+v %v", second, err)
	}
	encoded, _ := json.Marshal(first)
	if strings.Contains(string(encoded), source.Path) || strings.Contains(string(encoded), "private-secret") {
		t.Fatal("private data in budgeted records")
	}
}

func TestLocalClaudeDiscoveryResolvesSymlinkRoot(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, "config")
	actual := filepath.Join(home, "actual-projects")
	if err := os.MkdirAll(filepath.Join(actual, "-synthetic-project"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(actual, filepath.Join(config, "projects")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	path := filepath.Join(actual, "-synthetic-project", "old-session.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"old"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	sources, err := LocalClaudeSources(context.Background())
	if err != nil || len(sources) != 1 || sources[0].Harness != "claude" || sources[0].Type != "jsonl" {
		t.Fatalf("older transcript in symlinked root not discovered: count=%d err=%v", len(sources), err)
	}
	want, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	found, err := os.Stat(sources[0].Path)
	if err != nil || !os.SameFile(want, found) {
		t.Fatal("discovered source is not the synthetic transcript")
	}
	data, err := json.Marshal(sources)
	if err != nil || strings.Contains(string(data), path) || strings.Contains(string(data), actual) || strings.Contains(string(data), sources[0].Path) {
		t.Fatal("discovery leaked path in serialized sources")
	}
}

func TestLocalClaudeDiscoveryAllRootsAliasesAndResumedPaths(t *testing.T) {
	home := t.TempDir()
	actual := filepath.Join(home, "actual")
	first := filepath.Join(home, "first")
	second := filepath.Join(home, "second")
	for _, dir := range []string{filepath.Join(actual, "project"), filepath.Join(first, "projects", "project"), second} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(actual, filepath.Join(second, "projects")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	for _, path := range []string{filepath.Join(first, "projects", "project", "old.jsonl"), filepath.Join(actual, "project", "resumed.jsonl")} {
		if err := os.WriteFile(path, []byte(`{"sessionId":"same-session"}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(first, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(first, "projects", "project", "old.jsonl"), filepath.Join(first, "projects", "project", "alias.jsonl")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", strings.Join([]string{first, alias, second, filepath.Join(home, "unavailable")}, ","))
	sources, err := LocalClaudeSources(context.Background())
	if err != nil || len(sources) != 2 {
		t.Fatalf("discovery lost distinct paths or duplicated aliases: count=%d err=%v", len(sources), err)
	}
	aliasFirst, err := localClaudeSourcesFromDirs(context.Background(), []string{alias, first, second}, func(entry os.DirEntry) (os.FileInfo, error) { return entry.Info() })
	if err != nil || len(aliasFirst) != len(sources) {
		t.Fatal("aliased config root changed source count", err)
	}
	for i := range sources {
		if aliasFirst[i].Path != sources[i].Path {
			t.Fatal("Claude source identity depends on root order")
		}
	}
	seen := make(map[string]bool)
	for _, source := range sources {
		canonical, err := filepath.EvalSymlinks(source.Path)
		if err != nil || source.Harness != "claude" || source.Type != "jsonl" || seen[canonical] {
			t.Fatal("invalid or duplicate discovered source")
		}
		seen[canonical] = true
	}
	for _, path := range []string{filepath.Join(first, "projects", "project", "old.jsonl"), filepath.Join(actual, "project", "resumed.jsonl")} {
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil || !seen[canonical] {
			t.Fatal("distinct session path missing")
		}
	}
}

func TestLocalClaudeDiscoveryFailsClosedOnEntryInfoAndInvalidRoots(t *testing.T) {
	home := t.TempDir()
	valid := filepath.Join(home, "valid")
	if err := os.MkdirAll(filepath.Join(valid, "projects", "project"), 0700); err != nil {
		t.Fatal(err)
	}
	private := "synthetic-private-filename.jsonl"
	if err := os.WriteFile(filepath.Join(valid, "projects", "project", private), []byte("not-json-private-body\n"), 0600); err != nil {
		t.Fatal(err)
	}
	failed := func(sources []LocalActivitySource, err error) {
		t.Helper()
		if len(sources) != 0 || err == nil || err.Error() != "Claude source discovery failed" {
			t.Fatalf("discovery returned partial set or unsanitized error: count=%d err=%v", len(sources), err)
		}
	}
	failed(localClaudeSourcesFromDirs(context.Background(), []string{valid}, func(entry os.DirEntry) (os.FileInfo, error) {
		if entry.Name() == private {
			return nil, errors.New("private metadata error: " + private)
		}
		return entry.Info()
	}))
	fileRoot := filepath.Join(home, "file-root")
	if err := os.MkdirAll(fileRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fileRoot, "projects"), []byte("private-root"), 0600); err != nil {
		t.Fatal(err)
	}
	failed(localClaudeSourcesFromDirs(context.Background(), []string{valid, fileRoot}, func(entry os.DirEntry) (os.FileInfo, error) { return entry.Info() }))
	blocked := filepath.Join(home, "blocked-config")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	failed(localClaudeSourcesFromDirs(context.Background(), []string{valid, filepath.Join(blocked, "nested")}, func(entry os.DirEntry) (os.FileInfo, error) { return entry.Info() }))
	brokenRoot := filepath.Join(home, "broken-root")
	if err := os.MkdirAll(brokenRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "missing-target"), filepath.Join(brokenRoot, "projects")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	failed(localClaudeSourcesFromDirs(context.Background(), []string{valid, brokenRoot}, func(entry os.DirEntry) (os.FileInfo, error) { return entry.Info() }))
	danglingConfig := filepath.Join(home, "dangling-config")
	if err := os.Symlink(filepath.Join(home, "absent-config"), danglingConfig); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	failed(localClaudeSourcesFromDirs(context.Background(), []string{valid, danglingConfig}, func(entry os.DirEntry) (os.FileInfo, error) { return entry.Info() }))
	nested := filepath.Join(valid, "projects", "linked-project")
	if err := os.Symlink(filepath.Join(valid, "projects", "project"), nested); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	failed(localClaudeSourcesFromDirs(context.Background(), []string{valid}, func(entry os.DirEntry) (os.FileInfo, error) { return entry.Info() }))
}

func TestLocalClaudeDiscoveryLeavesMalformedContentToReader(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, "config")
	if err := os.MkdirAll(filepath.Join(config, "projects"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config, "projects", "malformed.jsonl")
	if err := os.WriteFile(path, []byte("private malformed line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	sources, err := LocalClaudeSources(context.Background())
	if err != nil || len(sources) != 1 {
		t.Fatalf("discovery read transcript content: count=%d err=%v", len(sources), err)
	}
	read, err := ReadLocalClaudeSource(context.Background(), sources[0], ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLCallback) || !read.Partial {
		t.Fatal("malformed line did not remain a partial reader failure")
	}
}

func TestLocalClaudeNegativeAndOverflowUsageRejected(t *testing.T) {
	for _, usage := range []string{
		`{"input_tokens":-1}`, `{"cache_creation_input_tokens":-1}`, `{"cache_read_input_tokens":-1}`,
		`{"output_tokens":-1}`, `{"total_tokens":-1}`, `{"input_tokens":` + strings.Repeat("9", 20) + `}`,
		`{"input_tokens":9223372036854775807,"cache_creation_input_tokens":1}`,
	} {
		source := localClaudeFixture(t, `{"type":"assistant","timestamp":"2026-11-25T10:00:00Z","sessionId":"s","message":{"id":"m","usage":`+usage+`}}`+"\n")
		read, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
		if !errors.Is(err, ErrClockoliJSONLCallback) || !read.Partial || read.Cursor.Offset != 0 || len(read.Records) != 0 {
			t.Fatalf("invalid usage was accepted: %s", usage)
		}
	}
	for _, usage := range []string{`{"output_tokens":-1}`, `{"input_tokens":9223372036854775807,"cache_creation_input_tokens":1}`} {
		source := localClaudeFixture(t, `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"s","usage":`+usage+`}`+"\n")
		read, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
		if !errors.Is(err, ErrClockoliJSONLCallback) || !read.Partial || len(read.Records) != 0 || read.Cursor.Offset != 0 {
			t.Fatal("invalid session-scoped usage was accepted")
		}
	}
	max := int64(math.MaxInt64)
	usage, ok := localClaudeUsage(&max, nil, nil, nil, nil)
	if !ok || usage.Input == nil || *usage.Input != math.MaxInt64 {
		t.Fatal("valid maximal count was rejected")
	}
}

func TestLocalClaudeUnknownSourceAndNoInferredBoundary(t *testing.T) {
	source := localClaudeFixture(t, `{"type":"assistant","timestamp":"2026-11-25T10:00:00Z","message":{"id":"m","usage":{"input_tokens":2}}}`+"\n"+`{"type":"system","timestamp":"2026-11-25T10:00:01Z","sessionId":"s","message":{"role":"assistant","usage":{"output_tokens":4}}}`+"\n"+`{"type":"assistant","timestamp":"2026-11-25T10:00:02Z","sessionId":"s","message":{"usage":{"input_tokens":5}}}`+"\n")
	read, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 1 || read.Records[0].Role != "assistant" || read.Records[0].Usage != nil || read.Records[0].NativeKey != "" || read.Records[0].TurnID != "" || read.Cursor.Offset == 0 {
		t.Fatal("missing session, system event, or unkeyed usage emitted ambiguous evidence")
	}
	invalid := source
	invalid.Type = "sqlite"
	_, err = ReadLocalClaudeSource(context.Background(), invalid, ClockoliJSONLCursor{})
	if err == nil || strings.Contains(err.Error(), source.Path) {
		t.Fatal("invalid source accepted or path leaked")
	}
}

func TestLocalClaudeToolResultContentRoleOnly(t *testing.T) {
	secret := "synthetic-tool-output-secret"
	source := localClaudeFixture(t, `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"session-a","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","content":"`+secret+`"}]}}`+"\n"+
		`{"type":"user","timestamp":"2026-11-25T10:00:01Z","sessionId":"session-a","message":{"role":"user","content":[{"type":"text","text":"`+secret+`"}]}}`+"\n")
	read, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 2 || read.Records[0].Role != "tool" || read.Records[1].Role != "user" {
		t.Fatalf("tool-result classification: count=%d err=%v", len(read.Records), err)
	}
	encoded, err := json.Marshal(read)
	if err != nil || strings.Contains(string(encoded), secret) || strings.Contains(string(encoded), "tool-1") {
		t.Fatal("tool-result body or native tool ID retained")
	}
}

func TestLocalClaudeSessionlessAppendAcrossRestart(t *testing.T) {
	source := localClaudeFixture(t, `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"session-a","message":{"role":"user"}}`+"\n"+
		`{"type":"assistant","timestamp":"2026-11-25T10:00:01Z","message":{"id":"m1","usage":{"output_tokens":3}}}`+"\n")
	first, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(first.Records) != 2 || first.Records[1].SessionID != "session-a" || first.Records[1].Usage == nil {
		t.Fatalf("sessionless first scan: count=%d err=%v", len(first.Records), err)
	}
	fh, err := os.OpenFile(source.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString(`{"type":"assistant","timestamp":"2026-11-25T10:00:02Z","message":{"id":"m1","usage":{"output_tokens":9}}}` + "\n")
	if closeErr := fh.Close(); err != nil || closeErr != nil {
		t.Fatal("append failed")
	}
	second, err := ReadLocalClaudeSource(context.Background(), source, first.Cursor)
	if err != nil || len(second.Records) != 1 || second.Records[0].SessionID != "session-a" || second.Records[0].NativeKey != "m1" || second.Records[0].Usage == nil || *second.Records[0].Usage.Output != 9 {
		t.Fatalf("sessionless restart append: count=%d err=%v", len(second.Records), err)
	}
}

func TestLocalClaudeExplicitSessionSwitch(t *testing.T) {
	source := localClaudeFixture(t, `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"a"}`+"\n"+
		`{"type":"system","timestamp":"2026-11-25T10:00:01Z","sessionId":"b"}`+"\n"+
		`{"type":"assistant","timestamp":"2026-11-25T10:00:02Z","message":{"id":"m","usage":{"output_tokens":2}}}`+"\n")
	read, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 2 || read.Records[0].SessionID != "a" || read.Records[1].SessionID != "b" {
		t.Fatal("explicit session update did not override first-line metadata")
	}
}

func TestLocalClaudeRestartAfterExplicitSessionSwitch(t *testing.T) {
	source := localClaudeFixture(t, `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"a"}`+"\n"+
		`{"type":"system","timestamp":"2026-11-25T10:00:01Z","sessionId":"b"}`+"\n")
	first, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(first.Records) != 1 || first.Records[0].SessionID != "a" {
		t.Fatalf("initial scan: count=%d err=%v", len(first.Records), err)
	}
	fh, err := os.OpenFile(source.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString(`{"type":"assistant","timestamp":"2026-11-25T10:00:02Z","message":{"id":"m"}}` + "\n")
	if closeErr := fh.Close(); err != nil || closeErr != nil {
		t.Fatal("append failed")
	}
	read, err := ReadLocalClaudeSource(context.Background(), source, first.Cursor)
	if err != nil || len(read.Records) != 1 || read.Records[0].SessionID != "b" {
		t.Fatalf("restart misattributed appended evidence: count=%d err=%v", len(read.Records), err)
	}
}

func TestLocalClaudeRestartAfterInPlacePrefixRewrite(t *testing.T) {
	a := `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"a"}` + "\n"
	b := `{"type":"system","timestamp":"2026-11-25T10:00:01Z","sessionId":"b"}` + "\n"
	source := localClaudeFixture(t, a+b)
	first, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(b, `"sessionId":"b"`, `"sessionId":"c"`, 1)
	if err := os.WriteFile(source.Path, []byte(a+changed+`{"type":"assistant","timestamp":"2026-11-25T10:00:02Z","message":{"id":"m"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	read, err := ReadLocalClaudeSource(context.Background(), source, first.Cursor)
	if err != nil || !read.Reset || len(read.Records) != 2 || read.Records[1].SessionID != "c" {
		t.Fatalf("rewritten prefix was misattributed: count=%d reset=%v err=%v", len(read.Records), read.Reset, err)
	}
}

func TestLocalClaudeMalformedRewrittenPrefixRemainsPartial(t *testing.T) {
	prefix := `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"a"}` + "\n"
	source := localClaudeFixture(t, prefix)
	first, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(prefix, `"sessionId":"a"`, `"sessionId":!a!`, 1)
	if err := os.WriteFile(source.Path, []byte(broken+`{"type":"assistant","timestamp":"2026-11-25T10:00:01Z","message":{"id":"m"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	read, err := ReadLocalClaudeSource(context.Background(), source, first.Cursor)
	if !errors.Is(err, ErrClockoliJSONLCallback) || !read.Partial || !read.Reset || len(read.Records) != 0 || read.Cursor.Offset != 0 {
		t.Fatalf("malformed rewritten prefix crossed cursor: count=%d reset=%v partial=%v err=%v", len(read.Records), read.Reset, read.Partial, err)
	}
}

func TestLocalClaudeRestartSkipsPreviouslyAcceptedContradictoryRoleUsage(t *testing.T) {
	source := localClaudeFixture(t, `{"type":"assistant","timestamp":"2026-11-25T10:00:00Z","sessionId":"a","message":{"role":"user","usage":{"output_tokens":-1}}}`+"\n")
	first, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(first.Records) != 0 || first.Cursor.Offset == 0 {
		t.Fatalf("contradictory role was not safely skipped: count=%d err=%v", len(first.Records), err)
	}
	fh, err := os.OpenFile(source.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString(`{"type":"assistant","timestamp":"2026-11-25T10:00:01Z","message":{"role":"assistant","id":"valid","usage":{"output_tokens":2}}}` + "\n")
	if closeErr := fh.Close(); err != nil || closeErr != nil {
		t.Fatal("append failed")
	}
	second, err := ReadLocalClaudeSource(context.Background(), source, first.Cursor)
	if err != nil || len(second.Records) != 1 || second.Records[0].SessionID != "a" || second.Records[0].NativeKey != "valid" || second.Records[0].Usage == nil || *second.Records[0].Usage.Output != 2 {
		t.Fatalf("accepted prefix blocked resumed evidence: count=%d err=%v", len(second.Records), err)
	}
}

func TestLocalClaudeMixedUserAndToolResultEvidence(t *testing.T) {
	secret := "synthetic-mixed-private-body"
	source := localClaudeFixture(t, `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"s","message":{"role":"user","content":[{"type":"text","text":"`+secret+`"},{"type":"tool_result","content":"`+secret+`"}]}}`+"\n")
	read, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 2 || read.Records[0].Role != "user" || read.Records[1].Role != "tool" || read.Records[0].Offset != read.Records[1].Offset {
		t.Fatalf("mixed blocks lost user or tool evidence: count=%d err=%v", len(read.Records), err)
	}
	encoded, err := json.Marshal(read)
	if err != nil || strings.Contains(string(encoded), secret) {
		t.Fatal("mixed block bodies retained")
	}
}

func TestLocalClaudePeekRejectsReplacement(t *testing.T) {
	source := localClaudeFixture(t, `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"old"}`+"\n")
	blocked := false
	read, err := readLocalClaudeSourceWithReader(context.Background(), source, ClockoliJSONLCursor{}, func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		replacement := path + ".replacement"
		if err := os.WriteFile(replacement, []byte(`{"type":"assistant","timestamp":"2026-11-25T10:00:01Z","message":{"id":"m","usage":{"output_tokens":7}}}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			blocked = windowsLockedRename(t, err)
			if !blocked {
				t.Fatal(err)
			}
		}
		return ReadClockoliJSONLSource(ctx, path, cursor, onLine)
	})
	if blocked {
		if err != nil || read.Partial || read.Reset || read.Cursor.Offset == 0 || read.Cursor.Offset != read.Cursor.SourceSize || len(read.Records) != 1 || read.Records[0].SessionID != "old" {
			t.Fatalf("locked source changed attribution: %+v %v", read, err)
		}
		return
	}
	if err == nil || !read.Partial || len(read.Records) != 0 || read.Cursor != (ClockoliJSONLCursor{}) || strings.Contains(err.Error(), source.Path) {
		t.Fatal("replaced source inherited an unrelated session or returned a committable cursor")
	}
}

func TestLocalClaudeSameLineScopesAndAtomicInvalidUsage(t *testing.T) {
	good := `{"type":"assistant","timestamp":"2026-11-25T10:00:00Z","sessionId":"s","usage":{"output_tokens":20},"message":{"id":"m","role":"assistant","usage":{"output_tokens":3}}}` + "\n"
	bad := `{"type":"assistant","timestamp":"2026-11-25T10:00:01Z","sessionId":"s","usage":{"output_tokens":25},"message":{"id":"m","role":"assistant","usage":{"output_tokens":-1}}}` + "\n"
	source := localClaudeFixture(t, good+bad)
	read, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLCallback) || !read.Partial || read.Cursor.Offset != int64(len(good)) || len(read.Records) != 2 {
		t.Fatal("invalid message usage leaked top-level usage from an uncommitted line")
	}
	if read.Records[0].Kind != "usage" || read.Records[0].NativeKey != "" || *read.Records[0].Usage.Output != 20 || read.Records[1].Kind != "message" || read.Records[1].NativeKey != "m" || *read.Records[1].Usage.Output != 3 {
		t.Fatal("session and message snapshots on one line were conflated")
	}
}

func TestLocalClaudeTopLevelSessionUsageAndUnknownTotal(t *testing.T) {
	source := localClaudeFixture(t, `{"type":"user","timestamp":"2026-11-25T10:00:00Z","sessionId":"s","message":{"role":"user"},"usage":{"input_tokens":10,"cache_creation_input_tokens":2,"cache_read_input_tokens":4,"output_tokens":8}}`+"\n"+
		`{"type":"assistant","timestamp":"2026-11-25T10:00:01Z","message":{"id":"m","usage":{"input_tokens":3,"total_tokens":42}}}`+"\n"+
		`{"type":"progress","timestamp":"2026-11-25T10:00:02Z","usage":{"total_tokens":50}}`+"\n")
	read, err := ReadLocalClaudeSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(read.Records) != 4 {
		t.Fatalf("usage scopes: count=%d err=%v", len(read.Records), err)
	}
	session := read.Records[0]
	if read.Records[1].Kind != "message" || read.Records[1].Role != "user" {
		t.Fatal("user role evidence missing next to session usage")
	}
	if session.Kind != "usage" || session.Role != "" || session.NativeKey != "" || session.TurnID != "" || session.SessionID != "s" || session.Usage == nil || session.Usage.Semantics != "cumulative" || session.Usage.Input == nil || *session.Usage.Input != 12 || session.Usage.CachedInput == nil || *session.Usage.CachedInput != 4 || session.Usage.Output == nil || *session.Usage.Output != 8 {
		t.Fatal("top-level counters were not isolated as session cumulative")
	}
	message := read.Records[2]
	if message.Kind != "message" || message.NativeKey != "m" || message.Usage == nil || message.Usage.Semantics != "cumulative" || message.Usage.Output != nil || message.Usage.Input == nil || *message.Usage.Input != 3 {
		t.Fatal("message total fabricated an output or lost replacement scope")
	}
	last := read.Records[3]
	if last.Kind != "usage" || last.Usage == nil || last.Usage.Output != nil || last.Usage.Input != nil || last.Usage.CachedInput != nil || last.SessionID != "s" {
		t.Fatal("session-only total fabricated a counter or lost association")
	}
}
