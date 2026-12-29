package ai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func localCodexFixture(t *testing.T, lines ...string) LocalActivitySource {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rollout-synthetic.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}
}

func TestLocalCodexIncrementalLifecycleUsageAndPrivacy(t *testing.T) {
	secret := "private-prompt-and-credential-xyz"
	source := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"parent","cwd":"/private/project"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"turn-a"}}`,
		`{"type":"response_item","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"`+secret+`"}]}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:03Z","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":60,"output_tokens":20,"reasoning_output_tokens":5},"last_token_usage":{"input_tokens":999}}}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:04Z","payload":{"type":"task_complete","turn_id":"turn-a"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:05Z","payload":{"type":"turn_aborted","turn_id":"turn-a"}}`,
	)
	got, err := ReadLocalCodexSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Partial || got.Reset || len(got.Records) != 5 {
		t.Fatal("unexpected initial record count/flags")
	}
	start, usage, end, abort := got.Records[0], got.Records[2], got.Records[3], got.Records[4]
	if start.Kind != "task_started" || start.Status != "started" || start.TurnID != "turn-a" || start.NativeKey != "turn-a" || start.SessionID != "parent" || start.OwnerID != "parent" || start.Timestamp.IsZero() {
		t.Fatal("start metadata mismatch")
	}
	if end.Kind != "task_complete" || end.Status != "completed" || abort.Kind != "turn_aborted" || abort.Status != "aborted" {
		t.Fatal("boundary evidence lost")
	}
	if usage.Usage == nil || usage.Usage.Semantics != "cumulative" || usage.Usage.Input == nil || *usage.Usage.Input != 40 || usage.Usage.CachedInput == nil || *usage.Usage.CachedInput != 60 || usage.Usage.Output == nil || *usage.Usage.Output != 20 || usage.Usage.Reasoning == nil || *usage.Usage.Reasoning != 5 {
		t.Fatal("usage normalization mismatch")
	}
	if !(start.Offset < got.Records[1].Offset && got.Records[1].Offset < usage.Offset && usage.Offset < end.Offset) {
		t.Fatal("offset identity not monotonic")
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{secret, "/private/project", source.Path, "credential"} {
		if strings.Contains(string(encoded), private) {
			t.Fatal("private data retained")
		}
	}
	again, err := ReadLocalCodexSource(context.Background(), source, got.Cursor)
	if err != nil || len(again.Records) != 0 {
		t.Fatal("unchanged source emitted records")
	}
	fh, err := os.OpenFile(source.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString(`{"type":"event_msg","timestamp":"2026-11-25T10:00:06Z","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":12,"cached_input_tokens":2,"output_tokens":3}}}}` + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if err = fh.Close(); err != nil {
		t.Fatal(err)
	}
	late, err := ReadLocalCodexSource(context.Background(), source, got.Cursor)
	if err != nil || len(late.Records) != 1 || late.Records[0].Usage == nil || late.Records[0].Usage.Semantics != "delta" || *late.Records[0].Usage.Input != 10 || late.Records[0].Usage.Reasoning != nil || late.Records[0].Offset != got.Cursor.Offset {
		t.Fatal("late usage append not preserved")
	}
}

func TestLocalCodexIncrementalParentForkAndInternal(t *testing.T) {
	parent := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"parent"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10,"output_tokens":0}}}}`,
	)
	child := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:10Z","payload":{"id":"child","forked_from_id":"parent"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:05Z","payload":{"type":"task_started","turn_id":"precreation"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:11Z","payload":{"type":"task_started","turn_id":"child-turn"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:12Z","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10,"output_tokens":0}}}}`,
	)
	p, err := ReadLocalCodexSource(context.Background(), parent, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := ReadLocalCodexSource(context.Background(), child, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Records) != 1 || len(c.Records) != 2 || p.Records[0].OwnerID != "parent" || c.Records[0].OwnerID != "parent" || c.Records[0].SessionID != "child" || c.Records[0].TurnID != "child-turn" || c.Records[1].Usage == nil {
		t.Fatal("fork owner or precreation filtering mismatch")
	}
	guardian := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"guardian","source":{"subagent":{"other":"guardian"}}}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"hidden"}}`,
	)
	g, err := ReadLocalCodexSource(context.Background(), guardian, ClockoliJSONLCursor{})
	if err != nil || len(g.Records) != 0 || g.Cursor.Offset == 0 {
		t.Fatal("internal session not safely consumed")
	}
}

func TestLocalCodexIncrementalPartialFailureAndReset(t *testing.T) {
	source := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"session"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"one"}}`,
		`not-json-secret`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"task_complete","turn_id":"one"}}`,
	)
	got, err := ReadLocalCodexSource(context.Background(), source, ClockoliJSONLCursor{})
	if !errors.Is(err, ErrClockoliJSONLCallback) || !got.Partial || len(got.Records) != 1 || got.Cursor.Offset <= got.Records[0].Offset || strings.Contains(err.Error(), "secret") {
		t.Fatal("failure did not preserve accepted prefix")
	}
	retry, err := ReadLocalCodexSource(context.Background(), source, got.Cursor)
	if !errors.Is(err, ErrClockoliJSONLCallback) || !retry.Partial || len(retry.Records) != 0 || retry.Cursor.Offset != got.Cursor.Offset {
		t.Fatal("failure gap skipped on retry")
	}
	if err := os.WriteFile(source.Path, []byte(`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"session"}}`+"\n"+`{"type":"event_msg","timestamp":"2026-11-25T10:00:03Z","payload":{"type":"turn_aborted","turn_id":"one"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reset, err := ReadLocalCodexSource(context.Background(), source, got.Cursor)
	if err != nil || !reset.Reset || len(reset.Records) != 1 || reset.Records[0].Offset <= 0 {
		t.Fatal("rewrite reset did not replay")
	}
	if !reset.Records[0].Timestamp.Equal(time.Date(2026, 11, 25, 10, 0, 3, 0, time.UTC)) {
		t.Fatal("timestamp changed")
	}
}

func TestLocalCodexBudgetRetainsAcceptedRecordsAndRetries(t *testing.T) {
	source := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"s","cwd":"private-path"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"one"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"task_complete","turn_id":"one"}}`,
	)
	budget := clockoliJSONLBudget{Records: 1, Bytes: 1024}
	reader := func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		return readClockoliJSONLSourceWithBudget(ctx, path, cursor, onLine, clockoliJSONLBudget{Records: 10, Bytes: budget.Bytes})
	}
	first, err := readLocalCodexSourceWithReaderAndBudget(context.Background(), source, ClockoliJSONLCursor{}, reader, budget)
	if !errors.Is(err, ErrClockoliJSONLBudget) || !first.Partial || len(first.Records) != 1 || first.Records[0].Kind != "task_started" {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := readLocalCodexSourceWithReaderAndBudget(context.Background(), source, first.Cursor, reader, budget)
	if err != nil || second.Partial || len(second.Records) != 1 || second.Records[0].Kind != "task_complete" || second.Records[0].Offset <= first.Records[0].Offset {
		t.Fatalf("second: %+v %v", second, err)
	}
	encoded, _ := json.Marshal(first)
	if strings.Contains(string(encoded), source.Path) || strings.Contains(string(encoded), "private-path") {
		t.Fatal("budget result leaked path or private metadata")
	}
}

func TestLocalCodexEventMessagesAreMetadataOnly(t *testing.T) {
	source := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"session"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"user_message","message":"private-prompt"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"agent_message","message":"private-reply"}}`,
	)
	got, err := ReadLocalCodexSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(got.Records) != 2 || got.Records[0].Role != "user" || got.Records[1].Role != "assistant" {
		t.Fatal("message role metadata mismatch")
	}
	encoded, err := json.Marshal(got)
	if err != nil || strings.Contains(string(encoded), "private-") {
		t.Fatal("message text retained")
	}
}

func TestLocalCodexEqualLastUsageRetainsBothSourceEvents(t *testing.T) {
	source := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"session"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"one"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:02Z","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":12,"output_tokens":3}}}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:03Z","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":12,"output_tokens":3}}}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:04Z","payload":{"type":"agent_message","message":"private"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:05Z","payload":{"type":"task_complete","turn_id":"one"}}`,
	)
	got, err := ReadLocalCodexSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Records) != 5 || got.Records[0].Kind != "task_started" || got.Records[1].Kind != "token_count" || got.Records[2].Kind != "token_count" || got.Records[3].Kind != "message" || got.Records[4].Kind != "task_complete" || got.Records[1].Offset == got.Records[2].Offset || got.Records[1].Usage.Semantics != "delta" || got.Records[2].Usage.Semantics != "delta" {
		t.Fatal("equal-valued delta events lost or lifecycle/message evidence missing")
	}
}

func TestLocalCodexPartialTotalFallsBackToLast(t *testing.T) {
	source := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"session"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":25},"last_token_usage":{"input_tokens":12,"output_tokens":3}}}}`,
	)
	got, err := ReadLocalCodexSource(context.Background(), source, ClockoliJSONLCursor{})
	if err != nil || len(got.Records) != 1 || got.Records[0].Usage == nil {
		t.Fatal("missing fallback usage", err)
	}
	u := got.Records[0].Usage
	if u.Semantics != "delta" || u.Input == nil || *u.Input != 12 || u.Output == nil || *u.Output != 3 || u.CachedInput != nil || u.Reasoning != nil {
		t.Fatal("partial total selected or unknown field invented")
	}
}

func TestLocalCodexRejectsReplacementBetweenPeekAndReader(t *testing.T) {
	source := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"old"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"old-turn"}}`,
	)
	replacement := localCodexFixture(t,
		`{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"new"}}`,
		`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"new-turn"}}`,
	)
	blocked := false
	got, err := readLocalCodexSourceWithReader(context.Background(), source, ClockoliJSONLCursor{}, func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
		if renameErr := os.Rename(replacement.Path, path); renameErr != nil {
			blocked = windowsLockedRename(t, renameErr)
			if !blocked {
				t.Fatal(renameErr)
			}
		}
		return ReadClockoliJSONLSource(ctx, path, cursor, onLine)
	})
	if blocked {
		if err != nil || got.Partial || got.Reset || got.Cursor.Offset == 0 || got.Cursor.Offset != got.Cursor.SourceSize || len(got.Records) != 1 || got.Records[0].SessionID != "old" {
			t.Fatalf("locked source changed attribution: %+v %v", got, err)
		}
		return
	}
	if err == nil || got.Cursor != (ClockoliJSONLCursor{}) || len(got.Records) != 0 || !got.Partial || strings.Contains(err.Error(), source.Path) || strings.Contains(err.Error(), "new-turn") {
		t.Fatal("cross-source metadata attribution not rejected safely")
	}
}

func TestLocalCodexRejectsInPlaceMetadataRewriteBetweenPeekAndReader(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
	}{
		{"session", `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"old-id"}}`, `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"new-id"}}`},
		{"parent", `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"child","forked_from_id":"old-id"}}`, `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"child","forked_from_id":"new-id"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := localCodexFixture(t, tc.before,
				`{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"synthetic-turn"}}`)
			if len(tc.before) != len(tc.after) {
				t.Fatal("fixture must preserve metadata line length")
			}
			got, err := readLocalCodexSourceWithReader(context.Background(), source, ClockoliJSONLCursor{}, func(ctx context.Context, path string, cursor ClockoliJSONLCursor, onLine func(int64, bool, []byte) error) (ClockoliJSONLReadResult, error) {
				fh, openErr := os.OpenFile(path, os.O_WRONLY, 0)
				if openErr != nil {
					t.Fatal(openErr)
				}
				if _, writeErr := fh.WriteAt([]byte(tc.after), 0); writeErr != nil {
					t.Fatal(writeErr)
				}
				if closeErr := fh.Close(); closeErr != nil {
					t.Fatal(closeErr)
				}
				return ReadClockoliJSONLSource(ctx, path, cursor, onLine)
			})
			if err == nil || err.Error() != "Codex source changed during read" || got.Cursor != (ClockoliJSONLCursor{}) || len(got.Records) != 0 || !got.Partial || strings.Contains(err.Error(), source.Path) || strings.Contains(err.Error(), "old-id") || strings.Contains(err.Error(), "new-id") {
				t.Fatal("in-place metadata rewrite returned mixed-source observations or unsafe error")
			}
			retry, retryErr := ReadLocalCodexSource(context.Background(), source, got.Cursor)
			if retryErr != nil || retry.Partial || len(retry.Records) != 1 || retry.Cursor.Offset == 0 || retry.Records[0].TurnID != "synthetic-turn" {
				t.Fatal("retry did not recover the rewritten source", retryErr)
			}
			if tc.name == "session" && (retry.Records[0].SessionID != "new-id" || retry.Records[0].OwnerID != "new-id") {
				t.Fatal("retry retained stale session metadata")
			}
			if tc.name == "parent" && (retry.Records[0].SessionID != "child" || retry.Records[0].OwnerID != "new-id") {
				t.Fatal("retry retained stale parent metadata")
			}
		})
	}
}

func TestLocalCodexSourcesDiscoveryAndTail(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	archive := filepath.Join(home, ".codex", "archived_sessions")
	if err := os.MkdirAll(archive, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(archive, "rollout-2026-11-25T10-00-00-synthetic.jsonl")
	prefix := `{"type":"session_meta","timestamp":"2026-11-25T10:00:00Z","payload":{"id":"discovered"}}` + "\n"
	unfinished := `{"type":"event_msg","timestamp":"2026-11-25T10:00:01Z","payload":{"type":"task_started","turn_id":"one"}}`
	if err := os.WriteFile(path, []byte(prefix+unfinished), 0600); err != nil {
		t.Fatal(err)
	}
	sources, err := LocalCodexSources(context.Background())
	canonical, pathErr := filepath.EvalSymlinks(path)
	if err != nil || pathErr != nil || len(sources) != 1 || sources[0].Path != canonical || sources[0].Harness != "codex" {
		t.Fatal("archive discovery mismatch")
	}
	result, err := ReadLocalCodexSource(context.Background(), sources[0], ClockoliJSONLCursor{})
	if err != nil || !result.Partial || len(result.Records) != 0 || result.Cursor.Offset != int64(len(prefix)) {
		t.Fatal("unfinished tail was consumed")
	}
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString("\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	continued, err := ReadLocalCodexSource(context.Background(), sources[0], result.Cursor)
	if err != nil || continued.Partial || len(continued.Records) != 1 || continued.Records[0].Offset != result.Cursor.Offset {
		t.Fatal("completed tail not resumed")
	}
}

func TestDesktopScreenshotAndCommittedPrefix(t *testing.T) {
	parts := []struct{ Type, Text string }{
		{"input_text", "# Files mentioned by the user:\nImage attachment: true\n## My request:\n"},
		{"input_text", "<image name=[Image #1]>"}, {"input_image", ""}, {"input_text", "</image>"}}
	if !codexContextOnly(parts) {
		t.Fatal("attachment counted as new instruction")
	}
	parts[0].Text += "Change the other project"
	if codexContextOnly(parts) {
		t.Fatal("suppressed new request")
	}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	line := `{"type":"session_meta","timestamp":"2026-12-10T13:00:00Z","payload":{"id":"single"}}` + "\n"
	if e := os.WriteFile(path, []byte(line+"uncollected-append\n"), 0600); e != nil {
		t.Fatal(e)
	}
	page, e := ReadCodexCommittedPage(context.Background(), LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}, ClockoliJSONLCursor{}, int64(len(line)))
	if !errors.Is(e, ErrClockoliJSONLBudget) || page.Cursor.Offset != int64(len(line)) || page.Reset {
		t.Fatal("read beyond committed newline", page.Cursor.Offset, e)
	}
}

func TestCodexCommittedResponseUsageDoesNotDuplicateCollectedStream(t *testing.T) {
	src := localCodexFixture(t,
		`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"thread"}}`,
		`{"timestamp":"2026-01-01T00:00:01Z","type":"token_usage_record","payload":{"thread_id":"thread","turn_id":"t","response_id":"first","usage":{"input_tokens":10,"cached_input_tokens":6,"output_tokens":5,"reasoning_output_tokens":3}}}`,
		`{"timestamp":"2026-01-01T00:00:02Z","type":"token_usage_record","payload":{"thread_id":"thread","turn_id":"t","response_id":"second","usage":{"input_tokens":40,"cached_input_tokens":10,"output_tokens":7}}}`,
		`{"timestamp":"2026-01-01T00:00:03Z","type":"compacted","payload":{"latest_token_usage_record":{"thread_token_usage":{"input_tokens":50,"cached_input_tokens":16,"output_tokens":12}}}}`,
		`{"timestamp":"2026-01-01T00:00:04Z","type":"token_usage_record","payload":{"thread_id":"other","turn_id":"t","response_id":"foreign","usage":{"input_tokens":1,"output_tokens":2}}}`)
	ctx := context.Background()
	collected, e := ReadLocalCodexSource(ctx, src, ClockoliJSONLCursor{})
	if e != nil || len(collected.Records) != 1 {
		t.Fatalf("overlapping streams in ledger: %v", e)
	}
	page, e := ReadCodexCommittedPage(ctx, src, ClockoliJSONLCursor{}, collected.Cursor.Offset)
	if e != nil || len(page.Records) != 3 {
		t.Fatal("response projection", e, len(page.Records))
	}
	u := page.Records[0].Usage
	if page.Records[0].NativeKey != "first" || *u.Input != 4 || *u.CachedInput != 6 || *u.Output != 5 || *u.Reasoning != 3 || page.Records[1].NativeKey != "second" {
		t.Fatal("lost first or pre-compaction response")
	}
}

func TestCodexCommittedSettingsKeepActiveChangesSeparateFromThreadSnapshots(t *testing.T) {
	src := localCodexFixture(t,
		`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"thread"}}`,
		`{"timestamp":"2026-01-01T00:00:01Z","type":"turn_context","payload":{"turn_id":"t","model":"model-a","effort":"high"}}`,
		`{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"thread_settings_applied","thread_id":"thread","thread_settings":{"model":"model-a","reasoning_effort":"medium"}}}`,
		`{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","metadata":{"harness_authored_configuration":true},"payload":{"type":"configuration_update","reasoning":{"effort":"low"}}}`,
		`{"timestamp":"2026-01-01T00:00:04Z","type":"event_msg","payload":{"type":"thread_settings_applied","thread_id":"thread","turn_id":"t","thread_settings":{"model":"model-b","reasoning_effort":"high"}}}`)
	ctx := context.Background()
	ordinary, err := ReadLocalCodexSource(ctx, src, ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := ReadCodexCommittedPage(ctx, src, ClockoliJSONLCursor{}, ordinary.Cursor.Offset)
	if err != nil {
		t.Fatal(err)
	}
	var updates []LocalActivityRecord
	for _, row := range page.Records {
		if row.Kind == "reasoning_update" {
			updates = append(updates, row)
		}
	}
	if len(updates) != 2 || updates[0].Effort != "low" || updates[1].TurnID != "t" || updates[1].Model != "model-b" {
		t.Fatalf("expected active and ambiguous targeted changes only: %+v", updates)
	}
}
