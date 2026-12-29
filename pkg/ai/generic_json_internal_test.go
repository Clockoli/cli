package ai

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/pkg/heartbeat"
	"github.com/Clockoli/cli/pkg/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImmediateChildPathsRejectsNonDirectoryAncestor(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "file-parent")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	paths, err := immediateChildPaths(filepath.Join(blocked, "nested"), "history.db")
	if err == nil || len(paths) != 0 || strings.Contains(err.Error(), root) {
		t.Fatalf("malformed root treated as absent or exposed: %d %v", len(paths), err)
	}
	paths, err = immediateChildPaths(filepath.Join(root, "absent", "nested"), "history.db")
	if err != nil || len(paths) != 0 {
		t.Fatalf("absent optional root rejected: %d %v", len(paths), err)
	}
}

func TestGenericAIKeyMatches(t *testing.T) {
	keys := []string{
		"", "_ -", "input_tokens", "InputTokens", "INPUT-TOKENS", "input tokens",
		"input", "inputtokensextra", "output_tokens", "Édit_文件", "édit文件", "\xff", "\ufffd",
	}
	for _, raw := range keys {
		for _, lookup := range keys {
			key := genericAIKey(lookup)
			assert.Equal(t, genericAIKey(raw) == key, genericAIKeyMatches(raw, key),
				"raw=%q lookup=%q", raw, lookup)
		}
	}
}

func TestGenericAIFieldLookupNestedContainers(t *testing.T) {
	for _, child := range []any{
		map[string]any{"Input-Tokens": 7},
		[]any{nil, map[string]any{"Input-Tokens": 7}},
		` {"Input-Tokens":7}`,
		` [{"Input-Tokens":7}]`,
		genericAICacheJSONText(`{"Input-Tokens":7}`),
	} {
		value := map[string]any{
			"a_scalar": "plain text", "b_invalid": "{invalid", "c_number": 123,
			"d_nil": nil, "e_bool": true, "f_first": child,
			"z_last": map[string]any{"input_tokens": 99},
		}
		// Nested matches retain alphabetical container precedence, including
		// objects and arrays encoded as JSON strings in SQLite columns.
		assert.Equal(t, int64(7), genericAIInt64(genericAIFind(value, "input_tokens")))
		number, ok := genericAINumericField(value, "input_tokens")
		require.True(t, ok)
		assert.Equal(t, int64(7), number)
		assert.Nil(t, genericAIFind(value, "missing"))
		_, ok = genericAINumericField(value, "missing")
		assert.False(t, ok)
	}
}

func TestGenericAITranscriptPathsPreferMessagesWithUsage(t *testing.T) {
	tests := []struct {
		name     string
		messages string
		wantBoth bool
	}{
		{name: "input", messages: `{"messages":[{"usage":{"input_tokens":12}}]}`},
		{name: "cached input", messages: `{"messages":[{"usage":{"cache_read_input_tokens":12}}]}`},
		{name: "cache creation", messages: `{"messages":[{"usage":{"cache_creation_input_tokens":12}}]}`},
		{name: "output", messages: `{"messages":[{"usage":{"output_tokens":12}}]}`},
		{name: "string count", messages: `{"messages":[{"usage":{"input_tokens":" 12 "}}]}`},
		{name: "later message", messages: `{"messages":[{"text":"hello"},{"usage":{"output_tokens":12}}]}`},
		{name: "no usage", messages: `{"messages":[{"text":"hello"}]}`, wantBoth: true},
		{name: "zero usage", messages: `{"messages":[{"input_tokens":0,"output_tokens":0}]}`, wantBoth: true},
		{name: "negative usage", messages: `{"messages":[{"input_tokens":-1}]}`, wantBoth: true},
		{name: "invalid count", messages: `{"messages":[{"input_tokens":"unknown"}]}`, wantBoth: true},
		{name: "malformed JSON", messages: `{"messages":`, wantBoth: true},
		{name: "non-object JSON", messages: `[null,42,"text"]`, wantBoth: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			original := filepath.Join(root, "session.json")
			messages := filepath.Join(root, "session.messages.json")

			require.NoError(t, os.WriteFile(original, []byte(`{"input_tokens":12}`), 0o600))
			require.NoError(t, os.WriteFile(messages, []byte(tt.messages), 0o600))

			provider := genericAIProvider{
				parser: ClineCLI{}, roots: []string{root},
				extensions: map[string]bool{".json": true}, preferMessagesFile: true,
			}
			got, err := provider.transcriptPaths()
			require.NoError(t, err)

			want := []string{messages}
			if tt.wantBoth {
				want = append(want, original)
			}

			assert.ElementsMatch(t, want, got)

			// Providers without this preference must retain both transcripts.
			provider.preferMessagesFile = false
			got, err = provider.transcriptPaths()
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{original, messages}, got)
		})
	}
}

func TestGenericAITranscriptHasTokensMissingFile(t *testing.T) {
	found, err := genericAITranscriptHasTokens(filepath.Join(t.TempDir(), "missing.json"))
	require.Error(t, err)
	assert.False(t, found)
}

func TestGenericAITranscriptPathsFiltersAndDeduplicates(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	require.NoError(t, os.Mkdir(nested, 0o700))

	cutoff := time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)

	for _, name := range []string{"session.JSONL", "messages.data", "ignored.txt", "old.jsonl"} {
		path := filepath.Join(nested, name)
		require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))

		modified := cutoff.Add(time.Hour)
		if name == "old.jsonl" {
			modified = cutoff.Add(-time.Hour)
		}

		require.NoError(t, os.Chtimes(path, modified, modified))
	}

	provider := genericAIProvider{
		parser: Droid{}, config: ParserConfig{After: cutoff},
		roots:      []string{"", filepath.Join(root, "missing"), root, nested},
		fileNames:  map[string]bool{"messages.data": true},
		extensions: map[string]bool{".jsonl": true},
	}
	got, err := provider.transcriptPaths()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		filepath.Join(nested, "session.JSONL"), filepath.Join(nested, "messages.data"),
	}, got)

	// Explicit file roots obey the same extension and modification-time filters.
	provider.roots = []string{
		filepath.Join(nested, "session.JSONL"), filepath.Join(nested, "ignored.txt"),
		filepath.Join(nested, "old.jsonl"),
	}
	got, err = provider.transcriptPaths()
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(nested, "session.JSONL")}, got)
}

func TestGenericAIJSONLinesDoesNotLogMalformedTranscriptContent(t *testing.T) {
	secret := "synthetic-private-prompt"
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(`{"prompt":"`+secret+`",invalid}`+"\n"), 0o600))
	var output bytes.Buffer
	ctx := log.ToContext(t.Context(), log.New(&output, log.WithVerbose(true)))
	_, err := genericAIJSONLines(ctx, "Droid", path)
	require.NoError(t, err)
	assert.NotContains(t, output.String(), secret, "malformed source content entered verbose logs")
	assert.NotContains(t, output.String(), path, "local source path entered verbose logs")
}

func TestGenericAIJSONLinesCanceled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte("{}\n"), 0o600))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got, err := genericAIJSONLines(ctx, "Droid", path)
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, got)

	provider := genericAIProvider{parser: Droid{}, roots: []string{path}, extensions: map[string]bool{".jsonl": true}}
	_, err = parseGenericAIProvider(ctx, provider)
	require.ErrorIs(t, err, context.Canceled)
}

func TestParseGenericAITranscriptMissingFile(t *testing.T) {
	for _, extension := range []string{".json", ".jsonl"} {
		t.Run(extension, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "missing"+extension)
			got, err := parseGenericAITranscript(t.Context(), genericAIProvider{parser: Droid{}}, path)
			require.Error(t, err)
			assert.Nil(t, got)
		})
	}
}

func TestGenericAIProviderMixedSourcesRetainBeatsAndRetryFailedFile(t *testing.T) {
	t.Setenv("WAKATIME_HOME", t.TempDir())
	root := t.TempDir()
	failed := filepath.Join(root, "a.jsonl")
	succeeded := filepath.Join(root, "b.jsonl")
	data := `{"timestamp":"2026-09-06T12:00:00Z","session_id":"file","input_tokens":11}` + "\n"
	require.NoError(t, os.WriteFile(failed, []byte(strings.Repeat("x", maxTranscriptLineSize+1)), 0o600))
	require.NoError(t, os.WriteFile(succeeded, []byte(data), 0o600))
	dbPath := filepath.Join(root, "events.db")
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE events (payload TEXT)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO events VALUES (?)`, `{"timestamp":"2026-09-06T12:01:00Z","session_id":"db","input_tokens":13}`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	corruptDB := filepath.Join(root, "corrupt.db")
	require.NoError(t, os.WriteFile(corruptDB, []byte("not a sqlite database"), 0o600))

	checkpoint := &parserCheckpoint{Sessions: make(map[string]*sessionCheckpoint)}
	provider := genericAIProvider{
		parser: QuickDesk{}, config: ParserConfig{checkpoint: checkpoint},
		roots: []string{root}, extensions: map[string]bool{".jsonl": true}, sqliteRoots: []string{corruptDB, dbPath},
	}
	got, err := parseGenericAIProvider(t.Context(), provider)
	require.ErrorContains(t, err, "transcript read incomplete")
	assert.ErrorContains(t, err, "sqlite store read incomplete")
	require.Len(t, got, 2)
	assert.ElementsMatch(t, []int64{11, 13}, []int64{got[0].AIInputTokens, got[1].AIInputTokens})
	assert.NotContains(t, err.Error(), root)
	_, markedFailed := checkpoint.Sources[failed]
	assert.False(t, markedFailed)
	_, markedSucceeded := checkpoint.Sources[succeeded]
	assert.True(t, markedSucceeded)

	require.NoError(t, os.WriteFile(failed, []byte(strings.Replace(data, `"input_tokens":11`, `"input_tokens":17`, 1)), 0o600))
	provider.sqliteRoots = []string{dbPath}
	got, err = parseGenericAIProvider(t.Context(), provider)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, int64(17), got[0].AIInputTokens)
}

func TestGenericAIProviderCancellationRetainsCompletedFile(t *testing.T) {
	t.Setenv("WAKATIME_HOME", t.TempDir())
	root := t.TempDir()
	file := filepath.Join(root, "session.jsonl")
	require.NoError(t, os.WriteFile(file, []byte(`{"timestamp":"2026-09-06T12:00:00Z","session_id":"file","input_tokens":11}`+"\n"), 0o600))
	dbPath := filepath.Join(root, "events.db")
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE events (payload TEXT)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO events VALUES ('{}')`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	provider := genericAIProvider{
		parser: QuickDesk{}, roots: []string{file}, extensions: map[string]bool{".jsonl": true},
		sqliteRoots: []string{dbPath}, sqliteEvents: func(string, map[string]any) []genericAIEvent { cancel(); return nil },
	}
	got, err := parseGenericAIProvider(ctx, provider)
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, got, 1)
	assert.Equal(t, int64(11), got[0].AIInputTokens)
}

func TestGenericAIPrivatePathsAbsentFromErrors(t *testing.T) {
	root := t.TempDir()
	blocking := filepath.Join(root, "private-component")
	require.NoError(t, os.WriteFile(blocking, nil, 0o600))
	private := filepath.Join(blocking, "session.jsonl")
	provider := genericAIProvider{parser: QuickDesk{}, roots: []string{private}, extensions: map[string]bool{".jsonl": true}}
	_, err := provider.transcriptPaths()
	require.Error(t, err)
	assert.NotContains(t, err.Error(), root)

	for _, ext := range []string{".json", ".jsonl"} {
		_, err := parseGenericAITranscript(t.Context(), provider, private+ext)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), root)
	}
	_, err = genericAISQLitePaths(QuickDesk{}, ParserConfig{}, []string{filepath.Join(blocking, "state.db")})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), root)
	_, err = parseGenericAISQLiteDB(t.Context(), provider, filepath.Join(blocking, "state.db"))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), root)
}

func TestGenericAITranscriptPathsRejectNonDirectoryAncestorWithoutDroppingIndependentFile(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "blocked")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	good := filepath.Join(root, "good.json")
	require.NoError(t, os.WriteFile(good, []byte(`{"timestamp":"2026-09-06T12:00:00Z","input_tokens":11}`), 0o600))
	provider := genericAIProvider{parser: QuickDesk{}, roots: []string{filepath.Join(blocked, "nested", "bad.json"), good}, extensions: map[string]bool{".json": true}}
	paths, err := provider.transcriptPaths()
	require.ErrorContains(t, err, "failed to stat")
	assert.NotContains(t, err.Error(), root)
	assert.Equal(t, []string{good}, paths)
}

func TestGenericAIJSONLinesContinueAfterMalformedRecordAndDiffCumulativeCounters(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	contents := strings.Join([]string{
		`{"timestamp":"2026-08-06T11:00:00Z","session_id":"session-1","cwd":"/workspace/project",` +
			`"usage":{"input_tokens":100,"cached_input_tokens":20,"output_tokens":40},` +
			`"tool":{"tool_name":"edit_file","file_path":"pkg/main.go","lines_added":7,"lines_removed":3}}`,
		`{"timestamp":"broken"`,
		`{"timestamp":"2026-08-06T11:45:00Z","unexpected":{"shape":true}}`,
		`{"timestamp":"2026-08-06T12:00:00Z","session_id":"session-1",` +
			`"usage":{"input_tokens":145,"cached_input_tokens":25,"output_tokens":60},` +
			`"tool":{"tool_name":"edit_file","file_path":"pkg/main.go","lines_added":9,"lines_removed":5}}`,
	}, "\n") + "\n"
	require.NoError(t, os.WriteFile(transcript, []byte(contents), 0o600))

	provider := genericAIProvider{
		parser:           Droid{},
		config:           ParserConfig{After: time.Date(2026, 8, 6, 11, 30, 0, 0, time.UTC)},
		tokenCounterMode: genericAICumulativeCounters,
		lineCounterMode:  genericAICumulativeCounters,
	}

	got, err := parseGenericAITranscript(t.Context(), provider, transcript)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, int64(45), got[0].AIInputTokens)
	assert.Equal(t, int64(5), got[0].AICachedInputTokens)
	assert.Equal(t, int64(20), got[0].AIOutputTokens)
	assert.Equal(t, "Droid session-1", got[0].Entity)
	assert.Equal(t, filepath.ToSlash(filepath.Join("/workspace/project", "pkg/main.go")), got[1].Entity)
	assert.Equal(t, 4, *got[1].AILineChanges)
}

func TestGenericAIJSONLinesUsePerEventTokenCountsByDefault(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	contents := strings.Join([]string{
		`{"timestamp":"2026-08-06T12:00:00Z","session_id":"session-1","input_tokens":10,"output_tokens":4}`,
		`{"timestamp":"2026-08-06T12:01:00Z","session_id":"session-1","input_tokens":6,"output_tokens":3}`,
	}, "\n") + "\n"
	require.NoError(t, os.WriteFile(transcript, []byte(contents), 0o600))

	provider := genericAIProvider{parser: Droid{}, config: ParserConfig{}}
	got, err := parseGenericAITranscript(t.Context(), provider, transcript)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, int64(10), got[0].AIInputTokens)
	assert.Equal(t, int64(4), got[0].AIOutputTokens)
	assert.Equal(t, int64(6), got[1].AIInputTokens)
	assert.Equal(t, int64(3), got[1].AIOutputTokens)
}

func TestGenericAIFileHeartbeatsIncludeModel(t *testing.T) {
	filePath := filepath.ToSlash(filepath.Join(t.TempDir(), "main.go"))
	tests := []struct {
		name      string
		config    ParserConfig
		userAgent string
	}{
		{
			name:      "standalone agent",
			userAgent: "grok/4.5 cursor-agent",
		},
		{
			name:      "fallback editor",
			config:    ParserConfig{FallbackUserAgent: "cursor/1.128.0 vscode-wakatime/30.2.1"},
			userAgent: "grok/4.5 cursor/1.128.0 cursor-agent vscode-wakatime/30.2.1",
		},
		{
			name: "file editor overrides fallback",
			config: ParserConfig{
				FallbackUserAgent: "cursor/1.128.0 vscode-wakatime/30.2.1",
				UserAgents:        map[string]string{filePath: "neovim/0.12 wakatime.nvim/12.0.0"},
			},
			userAgent: "grok/4.5 neovim/0.12 cursor-agent wakatime.nvim/12.0.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := genericAIEventHeartbeats(CursorAgent{}, tt.config, genericAIEvent{
				timestamp: time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC),
				sessionID: "session-1", model: "grok-4.5", filePath: filePath,
			})
			require.Len(t, got, 2)
			assert.Equal(t, heartbeat.FileType, got[1].EntityType)
			assert.Equal(t, tt.userAgent, got[1].UserAgent)
		})
	}
}

func TestGenericAIContainerModelsPreserveSessionAttribution(t *testing.T) {
	tests := []struct {
		name       string
		metadata   string
		messages   string
		wantModels []string
	}{
		{
			name:       "parent model",
			metadata:   `"model":"grok-4.5",`,
			messages:   `{"input_tokens":10,"file_path":"/workspace/main.go"},{"input_tokens":20}`,
			wantModels: []string{"grok/4.5", "grok/4.5", "grok/4.5"},
		},
		{
			name:       "parent model alias",
			metadata:   `"activeModel":"grok-4.5",`,
			messages:   `{"input_tokens":10}`,
			wantModels: []string{"grok/4.5"},
		},
		{
			name:       "message override persists after switch",
			metadata:   `"model":"grok-4.5",`,
			messages:   `{"input_tokens":10},{"model":"gpt-5.4","input_tokens":20},{"input_tokens":30}`,
			wantModels: []string{"grok/4.5", "gpt/5.4", "gpt/5.4"},
		},
		{
			name:       "session models remain independent",
			metadata:   `"model":"grok-4.5",`,
			messages:   `{"session_id":"other","model":"gpt-5.4","input_tokens":10},{"input_tokens":20}`,
			wantModels: []string{"gpt/5.4", "grok/4.5"},
		},
		{
			name:       "later message model is not parent metadata",
			messages:   `{"input_tokens":10},{"model":"gpt-5.4","input_tokens":20},{"input_tokens":30}`,
			wantModels: []string{"cursor-agent", "gpt/5.4", "gpt/5.4"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transcript := filepath.Join(t.TempDir(), "session.json")
			contents := `{"session_id":"session-1","updated_at":"2026-08-06T12:00:00Z",` +
				tt.metadata + `"messages":[` + tt.messages + `]}`
			require.NoError(t, os.WriteFile(transcript, []byte(contents), 0o600))

			provider := genericAIProvider{parser: CursorAgent{}, containerKey: "messages"}
			got, err := parseGenericAITranscript(t.Context(), provider, transcript)
			require.NoError(t, err)
			require.Len(t, got, len(tt.wantModels))

			for i, model := range tt.wantModels {
				assert.Equal(t, model, firstUserAgentToken(got[i].UserAgent))
			}
		})
	}
}

func TestGenericAIModelSurvivesMergingAppTokensIntoFile(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	contents := strings.Join([]string{
		`{"timestamp":"2026-08-06T12:00:00Z","session_id":"session-1","cwd":"/workspace/project",` +
			`"model":"grok-4.5","input_tokens":10,"cached_input_tokens":2,"output_tokens":4,` +
			`"tool":{"tool_name":"edit_file","file_path":"main.go","lines_added":2}}`,
		`{"timestamp":"2026-08-06T12:00:01Z","session_id":"session-1",` +
			`"input_tokens":6,"cached_input_tokens":1,"output_tokens":3,` +
			`"tool":{"tool_name":"edit_file","file_path":"main.go","lines_added":3}}`,
	}, "\n") + "\n"
	require.NoError(t, os.WriteFile(transcript, []byte(contents), 0o600))

	provider := genericAIProvider{
		parser: CursorAgent{},
		config: ParserConfig{FallbackUserAgent: "cursor/1.128.0 vscode-wakatime/30.2.1"},
	}
	got, err := parseGenericAITranscript(t.Context(), provider, transcript)
	require.NoError(t, err)
	require.Len(t, got, 4)

	got = replaceAppHeartbeats(got)
	require.Len(t, got, 3)
	assert.Equal(t, heartbeat.FileType, got[2].EntityType)
	assert.Equal(t, filepath.ToSlash(filepath.Join("/workspace/project", "main.go")), got[2].Entity)
	assert.Equal(t, "grok/4.5 cursor/1.128.0 cursor-agent vscode-wakatime/30.2.1", got[2].UserAgent)
	assert.Equal(t, int64(6), got[2].AIInputTokens)
	assert.Equal(t, int64(1), got[2].AICachedInputTokens)
	assert.Equal(t, int64(3), got[2].AIOutputTokens)
	require.NotNil(t, got[2].AILineChanges)
	assert.Equal(t, 3, *got[2].AILineChanges)
}

func TestGenericAIModelSwitchKeepsUsageTokensSeparate(t *testing.T) {
	config := ParserConfig{FallbackUserAgent: "cursor/1.128.0 vscode-wakatime/30.2.1"}
	stamp := time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)
	got := genericAIEventHeartbeats(CursorAgent{}, config, genericAIEvent{
		timestamp: stamp, sessionID: "session-1", model: "grok-4.5",
		filePath: "/workspace/project/main.go", lineChanges: heartbeat.PointerTo(3),
		input: 10, cachedInput: 2, output: 4,
	})
	got = append(got, genericAIEventHeartbeats(CursorAgent{}, config, genericAIEvent{
		timestamp: stamp.Add(time.Second), sessionID: "session-1", model: "gpt-5.4",
		input: 6, cachedInput: 1, output: 3,
	})...)

	got = replaceAppHeartbeats(got)
	require.Len(t, got, 3)
	assert.Equal(t, "grok/4.5 cursor/1.128.0 cursor-agent vscode-wakatime/30.2.1", got[1].UserAgent)
	assert.Zero(t, got[1].AIInputTokens)
	assert.Zero(t, got[1].AICachedInputTokens)
	assert.Zero(t, got[1].AIOutputTokens)
	assert.Equal(t, "gpt/5.4 cursor/1.128.0 cursor-agent vscode-wakatime/30.2.1", got[2].UserAgent)
	assert.Equal(t, int64(6), got[2].AIInputTokens)
	assert.Equal(t, int64(1), got[2].AICachedInputTokens)
	assert.Equal(t, int64(3), got[2].AIOutputTokens)
}

func TestGenericAIHeartbeatsSingleValueTimestampFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))

	info, err := os.Stat(path)
	require.NoError(t, err)

	value := map[string]any{"session_id": "session-1", "input_tokens": 10}
	provider := genericAIProvider{parser: Droid{}}

	got, err := genericAIHeartbeats(t.Context(), provider, path, []any{value})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, heartbeatTimestamp(info.ModTime()), got[0].Time)

	// A shared file timestamp must not manufacture dates for multiple events.
	got, err = genericAIHeartbeats(t.Context(), provider, path, []any{value, value})
	require.NoError(t, err)
	assert.Empty(t, got)

	got, err = genericAIHeartbeats(t.Context(), provider, path, nil)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestGenericAITimeFormats(t *testing.T) {
	want := time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		value any
		want  time.Time
	}{
		{name: "time value", value: want, want: want},
		{name: "RFC3339", value: "2026-08-06T12:00:00Z", want: want},
		{name: "timezone offset", value: "2026-08-06 14:00:00+02:00", want: want},
		{name: "SQL timestamp", value: "2026-08-06 12:00:00", want: want},
		{name: "seconds", value: float64(want.Unix()), want: want},
		{name: "integer seconds", value: int(want.Unix()), want: want},
		{name: "int64 seconds", value: want.Unix(), want: want},
		{name: "milliseconds", value: float64(want.UnixMilli()), want: want},
		{name: "microseconds", value: float64(want.UnixMicro()), want: want},
		{name: "nanoseconds", value: float64(want.UnixNano()), want: want},
		{name: "numeric string", value: "1786017600", want: want},
		{name: "fractional seconds", value: 1.25, want: time.Unix(1, 250000000)},
		{name: "negative seconds", value: -1.25, want: time.Unix(-2, 750000000)},
		{name: "negative milliseconds", value: -float64(want.UnixMilli()), want: time.Unix(-want.Unix(), 0)},
		{name: "negative microseconds", value: -float64(want.UnixMicro()), want: time.Unix(-want.Unix(), 0)},
		{name: "negative nanoseconds", value: -float64(want.UnixNano()), want: time.Unix(-want.Unix(), 0)},
		{name: "invalid string", value: "yesterday"},
		{name: "nil", value: nil},
		{name: "unsupported type", value: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.True(t, tt.want.Equal(genericAITime(tt.value)), "input: %v", tt.value)
		})
	}
}

func TestGenericAIPromptUserInputFlags(t *testing.T) {
	tests := []struct {
		name string
		flag any
		want string
	}{
		{name: "boolean true", flag: true, want: "first\nsecond"},
		{name: "boolean false", flag: false},
		{name: "string true", flag: " true ", want: "first\nsecond"},
		{name: "string false", flag: "false"},
		{name: "invalid string", flag: "unknown"},
		{name: "float true", flag: float64(1), want: "first\nsecond"},
		{name: "float false", flag: float64(0)},
		{name: "sqlite true", flag: int64(1), want: "first\nsecond"},
		{name: "sqlite false", flag: int64(0)},
		{name: "missing flag", flag: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			value := map[string]any{
				"is_user_input": tt.flag,
				"content": []any{
					map[string]any{"text": " first "}, nil,
					map[string]any{"text": "", "content": "second"},
				},
			}
			assert.Equal(t, tt.want, genericAIPrompt(value))
		})
	}
}

func TestGenericAIJSONLinesReadsTailOfLargeTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.jsonl")
	contents := `{"text":"` + strings.Repeat("x", maxTranscriptLineSize) + "\"}\n\n" +
		"{\"session_id\":\"recent\",\"input_tokens\":7}\n"
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))

	got, err := genericAIJSONLines(t.Context(), "Droid", path)
	require.NoError(t, err)
	assert.Equal(t, []any{map[string]any{"session_id": "recent", "input_tokens": float64(7)}}, got)
}

func TestGenericAIDiscoveryFailureRetainsIndependentSources(t *testing.T) {
	t.Setenv("WAKATIME_HOME", t.TempDir())
	root := t.TempDir()
	file := filepath.Join(root, "session.json")
	require.NoError(t, os.WriteFile(file, []byte(`{"timestamp":"2026-09-06T12:00:00Z","session_id":"file","input_tokens":11}`), 0o600))
	blocked := filepath.Join(root, "blocked")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	dbPath := filepath.Join(root, "events.db")
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE events (payload TEXT)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO events VALUES (?)`, `{"timestamp":"2026-09-06T12:01:00Z","session_id":"db","input_tokens":13}`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	corruptDB := filepath.Join(root, "corrupt.db")
	require.NoError(t, os.WriteFile(corruptDB, []byte("invalid database"), 0o600))

	provider := genericAIProvider{
		parser: QuickDesk{}, roots: []string{filepath.Join(blocked, "private.json"), file},
		extensions: map[string]bool{".json": true}, sqliteRoots: []string{dbPath, corruptDB},
	}
	got, err := parseGenericAIProvider(t.Context(), provider)
	require.ErrorContains(t, err, "failed to stat")
	assert.ErrorContains(t, err, "sqlite store read incomplete")
	assert.NotContains(t, err.Error(), root)
	require.Len(t, got, 2)
	assert.ElementsMatch(t, []int64{11, 13}, []int64{got[0].AIInputTokens, got[1].AIInputTokens})
}

func TestGenericAIEntryInfoFailureReportsPartialDiscovery(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.json", "b.json", "c.json"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(`{"input_tokens":1}`), 0o600))
	}
	provider := genericAIProvider{
		parser: QuickDesk{}, roots: []string{root}, extensions: map[string]bool{".json": true},
		entryInfo: func(entry os.DirEntry) (os.FileInfo, error) {
			if entry.Name() == "b.json" {
				return nil, errors.New("private-marker")
			}
			return entry.Info()
		},
	}
	paths, err := provider.transcriptPaths()
	require.ErrorContains(t, err, "failed to inspect")
	assert.NotContains(t, err.Error(), "private-marker")
	assert.ElementsMatch(t, []string{filepath.Join(root, "a.json"), filepath.Join(root, "c.json")}, paths)
	got, err := parseGenericAIProvider(t.Context(), provider)
	require.ErrorContains(t, err, "failed to inspect")
	require.Len(t, got, 2)
}

func TestGenericAIJSONFallbackScannerFailureRetainsUncheckpointedPrefix(t *testing.T) {
	t.Setenv("WAKATIME_HOME", t.TempDir())
	root := t.TempDir()
	path := filepath.Join(root, "session.json")
	valid := `{"timestamp":"2026-09-06T12:00:00Z","session_id":"file","input_tokens":11}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(valid+strings.Repeat("x", maxTranscriptLineSize+1)), 0o600))
	checkpoint := &parserCheckpoint{Sessions: make(map[string]*sessionCheckpoint)}
	provider := genericAIProvider{
		parser: QuickDesk{}, roots: []string{path}, extensions: map[string]bool{".json": true},
		config: ParserConfig{checkpoint: checkpoint},
	}
	got, err := parseGenericAIProvider(t.Context(), provider)
	require.ErrorContains(t, err, "transcript read incomplete")
	assert.NotContains(t, err.Error(), root)
	require.Len(t, got, 1)
	assert.Equal(t, int64(11), got[0].AIInputTokens)
	_, cached := checkpoint.Sources[path]
	assert.False(t, cached)
	require.NoError(t, os.WriteFile(path, []byte(valid), 0o600))
	got, err = parseGenericAIProvider(t.Context(), provider)
	require.NoError(t, err)
	require.Len(t, got, 1)
}

func TestGenericAIPreferenceScannerFailureIsReported(t *testing.T) {
	root := t.TempDir()
	original := filepath.Join(root, "session.json")
	messages := filepath.Join(root, "session.messages.json")
	require.NoError(t, os.WriteFile(original, []byte(`{"input_tokens":9}`), 0o600))
	require.NoError(t, os.WriteFile(messages, []byte(`{"messages":[{"input_tokens":11}]}`+"\n"+strings.Repeat("x", maxTranscriptLineSize+1)), 0o600))
	provider := genericAIProvider{
		parser: ClineCLI{}, roots: []string{root}, extensions: map[string]bool{".json": true},
		preferMessagesFile: true,
	}
	paths, err := provider.transcriptPaths()
	require.ErrorContains(t, err, "failed to inspect")
	assert.NotContains(t, err.Error(), root)
	assert.Equal(t, []string{messages}, paths)
}
