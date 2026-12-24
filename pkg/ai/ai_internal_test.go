package ai

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/pkg/log"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type panicParser struct{}

func (panicParser) Parse(context.Context) (Heartbeats, error) {
	panic("OOM")
}

func (panicParser) Name() string {
	return "panic"
}

type heartbeatsParser struct{}

func (heartbeatsParser) Parse(context.Context) (Heartbeats, error) {
	return make(Heartbeats, 2), nil
}

func (heartbeatsParser) Name() string {
	return "heartbeats"
}

type errorParser struct{}

type mixedSQLitePanicParser struct{ provider genericAIProvider }

func (p mixedSQLitePanicParser) Parse(ctx context.Context) (Heartbeats, error) {
	return parseGenericAIProvider(ctx, p.provider)
}

func (mixedSQLitePanicParser) Name() string { return "mixed-sqlite-panic" }

func (errorParser) Parse(context.Context) (Heartbeats, error) {
	return nil, errors.New("failed")
}

func (errorParser) Name() string {
	return "error"
}

func TestParseHeartbeats_Panic(t *testing.T) {
	heartbeats, err := parseHeartbeats(t.Context(), panicParser{}, nil)

	require.Error(t, err)
	assert.Nil(t, heartbeats)
	assert.Contains(t, err.Error(), "panicked: OOM")
}

func TestParseHeartbeats_PanicReportsDiagnostic(t *testing.T) {
	var report aiPanicReport

	heartbeats, err := parseHeartbeats(t.Context(), panicParser{}, func(r aiPanicReport) {
		report = r
	})

	require.Error(t, err)
	assert.Nil(t, heartbeats)
	assert.Equal(t, "panic", report.ParserName)
	assert.Equal(t, "OOM", report.Recovered)
	assert.Contains(t, report.Stack, "panicParser.Parse")
}

func TestParseHeartbeats_Success(t *testing.T) {
	heartbeats, err := parseHeartbeats(t.Context(), heartbeatsParser{}, nil)

	require.NoError(t, err)
	assert.Len(t, heartbeats, 2)
}

func TestParseHeartbeats_Error(t *testing.T) {
	heartbeats, err := parseHeartbeats(t.Context(), errorParser{}, nil)

	require.EqualError(t, err, "failed")
	assert.Nil(t, heartbeats)
}

// Exercise the collector boundary: file failure must not discard a committed
// SQLite row or resend a valid prefix of an unchanged malformed file.
func TestAISyncMixedGenericSourcesPartialRetry(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WAKATIME_HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	paths, err := kiloCodePaths(t.Context())
	require.NoError(t, err)
	root := paths.roots[0]
	require.NoError(t, os.MkdirAll(filepath.Join(root, "task"), 0o700))
	file := filepath.Join(root, "task", "ui_messages.json")
	line := `{"timestamp":"2026-09-06T12:02:00Z","session_id":"file","input_tokens":11}` + "\n"
	require.NoError(t, os.WriteFile(file, []byte(line+strings.Repeat("x", maxTranscriptLineSize+1)), 0o600))
	require.NoError(t, os.MkdirAll(paths.sqliteRoots[0], 0o700))
	dbPath := filepath.Join(paths.sqliteRoots[0], "state.db")
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE events (payload TEXT)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO events VALUES (?)`, `{"timestamp":"2026-09-06T12:01:00Z","session_id":"db","input_tokens":13}`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	badDB := filepath.Join(paths.sqliteRoots[0], "broken.db")
	require.NoError(t, os.WriteFile(badDB, []byte("not a database"), 0o600))
	v := viper.New()
	v.Set("internal-config", filepath.Join(home, "internal.cfg"))
	var logs bytes.Buffer
	ctx := log.ToContext(t.Context(), log.New(&logs))
	sync := func() Heartbeats {
		t.Helper()
		got, err := parseAIHeartbeats(ctx, time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC), nil, Config{V: v})
		require.NoError(t, err)
		var result Heartbeats
		for _, h := range got {
			if h.AISession == "file" || h.AISession == "db" || h.AISession == "db-new" {
				result = append(result, h)
			}
		}
		return result
	}
	first := sync()
	require.Len(t, first, 2, "file prefix and independently committed SQLite row")
	assert.ElementsMatch(t, []int64{11, 13}, []int64{first[0].AIInputTokens, first[1].AIInputTokens})
	assert.NotContains(t, logs.String(), root)
	assert.Empty(t, sync(), "unchanged malformed file must not duplicate prefix or cursor rows")
	require.NoError(t, os.WriteFile(file, []byte(line+`{"timestamp":"2026-09-06T12:03:00Z","session_id":"file","input_tokens":17}`+"\n"), 0o600))
	require.NoError(t, os.Remove(badDB))
	db, err = sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO events VALUES (?)`, `{"timestamp":"2026-09-06T12:02:30Z","session_id":"db-new","input_tokens":19}`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	third := sync()
	require.Len(t, third, 2, "successful file filtering must leave older SQLite rows intact")
	assert.ElementsMatch(t, []int64{17, 19}, []int64{third[0].AIInputTokens, third[1].AIInputTokens})
	assert.Empty(t, sync())
}

func TestMixedSQLiteCursorRowsSurviveLaterTablePanic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WAKATIME_HOME", home)
	dbPath := filepath.Join(home, "provider.db")
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	for _, table := range []string{"first", "second"} {
		_, err = db.Exec(`CREATE TABLE ` + table + ` (payload TEXT)`)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO `+table+` VALUES (?)`, `{"timestamp":"2026-09-06T12:01:00Z","session_id":"`+table+`","input_tokens":13}`)
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())
	filePath := filepath.Join(home, "messages.json")
	require.NoError(t, os.WriteFile(filePath, []byte(`{"timestamp":"2026-09-06T12:02:00Z","session_id":"file","input_tokens":7}`), 0o600))

	panicSecond := true // Provider-local callback, never a process-global hook.
	parser := mixedSQLitePanicParser{}
	parser.provider = genericAIProvider{
		parser: parser, roots: []string{filePath}, extensions: map[string]bool{".json": true},
		sqliteRoots: []string{dbPath}, sqliteTables: []string{"first", "second"},
		config: ParserConfig{After: time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)},
		sqliteEvents: func(table string, row map[string]any) []genericAIEvent {
			if table == "second" && panicSecond {
				panic("synthetic second table failure")
			}
			return []genericAIEvent{genericAIEventFromValue(genericAISQLiteDecodeRow(row))}
		},
	}
	ctx := context.WithValue(t.Context(), genericAIResultKey{}, &genericAIResult{})
	parsed, parseErr := parseHeartbeats(ctx, parser, nil)
	require.ErrorContains(t, parseErr, "synthetic second table failure")
	require.Empty(t, parsed, "panic boundary clears direct parser result")
	cursorPath, err := genericAISQLiteCursorPath(ctx, parser.provider, dbPath, "first")
	require.NoError(t, err)
	cursor, err := readGenericAISQLiteCursor(cursorPath)
	require.NoError(t, err)
	require.NotNil(t, cursor.RowID, "first table has already committed its cursor")
	got := collectAIParserHeartbeats(ctx, nil, parser, parsed, parseErr, nil, nil)
	require.Len(t, got, 2, "file and cursor-backed first table row must survive later panic")
	assert.Equal(t, "file", got[0].AISession)
	assert.Equal(t, int64(7), got[0].AIInputTokens)
	assert.Equal(t, "first", got[1].AISession)
	assert.Equal(t, int64(13), got[1].AIInputTokens)

	panicSecond = false
	ctx = context.WithValue(t.Context(), genericAIResultKey{}, &genericAIResult{})
	parsed, parseErr = parseHeartbeats(ctx, parser, nil)
	require.NoError(t, parseErr)
	got = collectAIParserHeartbeats(ctx, nil, parser, parsed, parseErr, nil, nil)
	require.Len(t, got, 2, "uncheckpointed file repeats, but committed SQLite row does not")
	assert.Equal(t, "file", got[0].AISession)
	assert.Equal(t, "second", got[1].AISession)
}

func TestCaptureAIParsingLogsVerbose(t *testing.T) {
	var output bytes.Buffer

	logger := log.New(&output, log.WithVerbose(true))
	ctx := log.ToContext(t.Context(), logger)

	captured, reset := captureAIParsingLogs(ctx)

	logger.Debugln("captured debug")
	reset()
	logger.Debugln("after reset")

	assert.Contains(t, output.String(), "captured debug")
	assert.Contains(t, output.String(), "after reset")
	assert.Contains(t, captured.String(), "captured debug")
	assert.NotContains(t, captured.String(), "after reset")
}

func TestSendAIPanicDiagnostics(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("NO_PROXY", "*")

	var called bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		called = true

		assert.Equal(t, http.MethodPost, req.Method)
		assert.Equal(t, "/plugins/errors", req.URL.Path)
		assert.Equal(t, "application/json", req.Header.Get("Content-Type"))
		assert.NotEmpty(t, req.Header.Get("Authorization"))

		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)

		var payload struct {
			ErrorMessage string `json:"error_message"`
			IsPanic      bool   `json:"is_panic"`
			Logs         string `json:"logs"`
			Plugin       string `json:"plugin"`
			Stack        string `json:"stacktrace"`
		}

		require.NoError(t, json.Unmarshal(body, &payload))
		assert.Equal(t, `ai parser "panic" panicked: OOM`, payload.ErrorMessage)
		assert.True(t, payload.IsPanic)
		assert.Equal(t, "parser logs", payload.Logs)
		assert.Equal(t, "plugin/0.0.1", payload.Plugin)
		assert.Equal(t, "stack", payload.Stack)

		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	v := newDiagnosticViper(server.URL)

	err := sendAIPanicDiagnostics(t.Context(), v, aiPanicReport{
		Logs:       "parser logs",
		ParserName: "panic",
		Recovered:  "OOM",
		Stack:      "stack",
	})

	require.NoError(t, err)
	assert.True(t, called)
}

func TestSendAIPanicDiagnosticsErrorBranches(t *testing.T) {
	err := sendAIPanicDiagnostics(t.Context(), nil, aiPanicReport{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing viper instance")

	err = sendAIPanicDiagnostics(t.Context(), viper.New(), aiPanicReport{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load API parameters")

	v := newDiagnosticViper("http://127.0.0.1")
	v.Set("ssl-certs-file", filepath.Join(t.TempDir(), "missing.pem"))

	err = sendAIPanicDiagnostics(t.Context(), v, aiPanicReport{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to set up ssl cert file option")

	v = newDiagnosticViper("http://127.0.0.1")
	v.Set("proxy", "%")

	err = sendAIPanicDiagnostics(t.Context(), v, aiPanicReport{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to set up proxy option")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	v = newDiagnosticViper(server.URL)
	v.Set("no-ssl-verify", true)
	require.NoError(t, sendAIPanicDiagnostics(t.Context(), v, aiPanicReport{}))

	certFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(certFile, []byte("not a cert"), 0600))

	v = newDiagnosticViper(server.URL)
	v.Set("ssl-certs-file", certFile)
	require.NoError(t, sendAIPanicDiagnostics(t.Context(), v, aiPanicReport{}))
}

func newDiagnosticViper(apiURL string) *viper.Viper {
	v := viper.New()
	v.Set("api-url", apiURL)
	v.Set("key", "00000000-0000-4000-8000-000000000000")
	v.Set("plugin", "plugin/0.0.1")
	v.Set("timeout", 5)

	return v
}
