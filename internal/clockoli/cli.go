package clockoli

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/clockoligit"
	"github.com/Clockoli/cli/internal/terminalui"
	"github.com/Clockoli/cli/pkg/ai"
	"github.com/Clockoli/cli/pkg/heartbeat"
	"github.com/Clockoli/cli/pkg/log"
)

const Version = "0.1.0-dev"

// Set by the packaging workflow. Local builds can use Go's VCS metadata.
var buildRevision string

func reportVersion(out io.Writer) {
	revision := buildRevision
	if revision == "" {
		if build, ok := debug.ReadBuildInfo(); ok {
			for _, setting := range build.Settings {
				if setting.Key == "vcs.revision" {
					revision = setting.Value
					break
				}
			}
		}
	}
	if revision == "" {
		revision = "Unknown"
	}
	ui := terminalui.New(out)
	ui.Heading("Clockoli " + Version)
	ui.Text("Build: " + revision[:min(8, len(revision))])
	ui.Text("Platform: " + runtime.GOOS + "/" + runtime.GOARCH)
}

type event struct {
	Harness   string    `json:"harness"`
	SessionID string    `json:"session_id,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Kind      string    `json:"kind"`
}

type turn struct {
	SessionID string     `json:"session_id"`
	ID        string     `json:"id"`
	Start     *time.Time `json:"started_at,omitempty"`
	End       *time.Time `json:"ended_at,omitempty"`
	Status    string     `json:"status"`
	ElapsedMS *int64     `json:"elapsed_ms,omitempty"`
}

type messageEvent struct {
	SessionID string    `json:"session_id"`
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Role      string    `json:"role"`
}

type sourceReport struct {
	Harness  string         `json:"harness"`
	State    string         `json:"state"`
	Events   []event        `json:"events"`
	Turns    []turn         `json:"turns,omitempty"`
	Messages []messageEvent `json:"messages,omitempty"`
	Warnings int            `json:"warnings"`
}

type scanReport struct {
	SchemaVersion int            `json:"schema_version"`
	Mode          string         `json:"mode"`
	Since         time.Time      `json:"since"`
	Sources       []sourceReport `json:"sources"`
}

// Do not print inherited parser diagnostics: they can include prompt content
// and absolute file paths. Count warnings/errors instead.
type warningCounter struct{ count int }

func (w *warningCounter) Write(p []byte) (int, error) {
	var data struct {
		Level string `json:"level"`
	}
	if json.Unmarshal(p, &data) == nil && (data.Level == "warn" || data.Level == "error" || data.Level == "dpanic" || data.Level == "panic") {
		w.count++
	}
	return len(p), nil
}

func identifier(key []byte, parts ...string) string {
	h := hmac.New(sha256.New, key)
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func projectEvent(key []byte, name string, h heartbeat.Heartbeat, since time.Time) (event, bool) {
	if math.IsNaN(h.Time) || math.IsInf(h.Time, 0) || h.Time <= 0 || h.Time > 253402300799 {
		return event{}, false
	}
	seconds, fraction := math.Modf(h.Time)
	stamp := time.Unix(int64(seconds), int64(fraction*1e9)).UTC()
	if stamp.Before(since) {
		return event{}, false
	}
	kind := "observed_activity"
	if h.AIPromptLength > 0 {
		kind = "prompt"
	} else if h.IsWrite != nil && *h.IsWrite {
		kind = "file_write"
	} else if h.AIInputTokens > 0 || h.AICachedInputTokens > 0 || h.AIOutputTokens > 0 {
		kind = "usage"
	}
	result := event{Harness: name, Timestamp: stamp, Kind: kind}
	if h.AISession != "" {
		result.SessionID = identifier(key, name, h.AISession)
	}
	return result, true
}

func projectTurn(key []byte, t ai.LocalTurn) turn {
	result := turn{SessionID: identifier(key, "codex", t.SessionID), ID: identifier(key, "codex", t.SessionID, t.TurnID), Status: t.Status}
	if !t.Start.IsZero() {
		stamp := t.Start.UTC()
		result.Start = &stamp
	}
	if !t.End.IsZero() {
		stamp := t.End.UTC()
		result.End = &stamp
	}
	if result.Start != nil && result.End != nil && !t.End.Before(t.Start) && (t.Status == "completed" || t.Status == "aborted") {
		elapsed := t.End.Sub(t.Start).Milliseconds()
		result.ElapsedMS = &elapsed
	}
	return result
}

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 2 && args[0] == "status" && args[1] == "--watch" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := terminalui.Watch(ctx, stdout, func(ui terminalui.UI) error {
			connection, err := clockoligit.Connection()
			return showLifecycleUI(ui, connection, err, localBackgroundScheduler)
		}); err != nil {
			terminalui.New(stderr).Note(terminalui.Failure, "Clockoli: "+err.Error())
			return 1
		}
		return 0
	}
	if len(args) > 0 && (args[0] == "init" || args[0] == "start" || args[0] == "stop" || args[0] == "status" && (len(args) == 1 || len(args) == 2 && (args[1] == "--help" || args[1] == "-h"))) {
		if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
			if args[0] == "status" {
				fmt.Fprintln(stdout, "Usage: clockoli status [--watch]")
			} else {
				fmt.Fprintln(stdout, "Usage: clockoli "+args[0])
			}
			return 0
		}
		if len(args) != 1 {
			fmt.Fprintln(stderr, "Usage: clockoli "+args[0])
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := runLifecycle(ctx, args[0], stdout); err != nil {
			terminalui.New(stderr).Note(terminalui.Failure, "Clockoli: "+err.Error())
			return 1
		}
		return 0
	}
	if len(args) > 0 && args[0] == "import-chats" {
		return runImportChats(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "match-chats" {
		return runMatchChats(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "import-chatgpt" {
		return runImportChatGPT(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "match-chatgpt" {
		return runMatchChatGPT(args[1:], stdout, stderr)
	}
	if len(args) == 2 && args[0] == "help" && args[1] == "diagnostics" {
		writeDiagnosticsHelp(stdout)
		return 0
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(stdout, "Clockoli CLI "+Version+"\nUsage: clockoli init | start | stop | status [--watch]")
		return 0
	}
	if args[0] == "version" || args[0] == "--version" {
		reportVersion(stdout)
		return 0
	}
	if args[0] == "generic" {
		return runGeneric(args[1:], stdout, stderr)
	}
	if args[0] == "attribution" {
		return runAttribution(args, stdout, stderr)
	}
	if args[0] == "status" || args[0] == "stats" || args[0] == "diagnose" {
		return runPersistentRead(args, stdout, stderr)
	}
	if args[0] == "collect" {
		return runPersistentCollect(args, stdout, stderr)
	}
	if args[0] == "import" {
		return runTimeImport(args, stdout, stderr)
	}
	if args[0] == "enrich" {
		return runTimeEnrichment(args, stdout, stderr)
	}
	if args[0] == "match" || args[0] == "report" || args[0] == "candidates" || args[0] == "explain" || args[0] == "decide" {
		return runTimeAttribution(args, stdout, stderr)
	}
	if args[0] != "scan" {
		fmt.Fprintln(stderr, "Unknown Clockoli command. Run clockoli --help.")
		return 2
	}
	flags := flag.NewFlagSet("scan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	sinceText := flags.String("since", time.Now().UTC().Add(-24*time.Hour).Format(time.RFC3339), "earliest observation (RFC3339)")
	harness := flags.String("harness", "all", "agent harness")
	if err := flags.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "Unexpected arguments")
		return 2
	}
	since, err := time.Parse(time.RFC3339, *sinceText)
	if err != nil {
		fmt.Fprintln(stderr, "Invalid --since: use RFC3339")
		return 2
	}
	names := []string{"codex", "claude", "hermes", "opencode"}
	if *harness != "all" {
		switch *harness {
		case "codex", "claude", "hermes", "opencode":
			names = []string{*harness}
		default:
			fmt.Fprintln(stderr, "Unknown harness")
			return 2
		}
	}
	cache, err := os.MkdirTemp("", "clockoli-scan-")
	if err != nil {
		fmt.Fprintln(stderr, "Cannot create isolated scan cache")
		return 1
	}
	defer os.RemoveAll(cache)
	// Snapshot mode intentionally has ephemeral pseudonyms and cursors. Durable
	// per-device identity and transactional cursor commits belong to daemon sync.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		fmt.Fprintln(stderr, "Cannot generate scan identity")
		return 1
	}
	report := scanReport{SchemaVersion: 1, Mode: "local_snapshot", Since: since.UTC(), Sources: []sourceReport{}}
	failed := false
	for _, name := range names {
		warnings := &warningCounter{}
		ctx := log.ToContext(context.Background(), log.New(warnings))
		source := sourceReport{Harness: name, State: "observed", Events: []event{}}
		hh, err := ai.LocalScan(ctx, name, filepath.Join(cache, name), since)
		if err != nil {
			source.State = "partial"
			failed = true
		}
		for _, h := range hh {
			if e, ok := projectEvent(key, name, h, since); ok {
				source.Events = append(source.Events, e)
			}
		}
		sort.Slice(source.Events, func(i, j int) bool {
			a, b := source.Events[i], source.Events[j]
			if !a.Timestamp.Equal(b.Timestamp) {
				return a.Timestamp.Before(b.Timestamp)
			}
			if a.SessionID != b.SessionID {
				return a.SessionID < b.SessionID
			}
			return strings.Compare(a.Kind, b.Kind) < 0
		})
		if name == "codex" {
			turns, skipped, err := ai.LocalCodexTurns(ctx, since)
			warnings.count += skipped
			if err != nil {
				source.State = "partial"
				failed = true
			}
			for _, t := range turns {
				source.Turns = append(source.Turns, projectTurn(key, t))
			}
		}
		if name == "hermes" {
			messages, err := ai.LocalHermesMessages(ctx, since)
			if err != nil {
				source.State = "partial"
				failed = true
			}
			for _, m := range messages {
				source.Messages = append(source.Messages, messageEvent{
					SessionID: identifier(key, "hermes", m.SessionID),
					ID:        identifier(key, "hermes", m.SessionID, m.ID),
					Timestamp: m.Timestamp.UTC(), Role: m.Role,
				})
			}
		}
		source.Warnings = warnings.count
		if source.Warnings > 0 {
			source.State = "partial"
			failed = true
		}
		if source.State == "observed" && len(source.Events) == 0 && len(source.Turns) == 0 && len(source.Messages) == 0 {
			source.State = "no_observations"
		}
		report.Sources = append(report.Sources, source)
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintln(stderr, "Cannot write scan report")
		return 1
	}
	if failed {
		return 1
	}
	return 0
}
