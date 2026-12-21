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
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/pkg/ai"
	"github.com/Clockoli/cli/pkg/heartbeat"
	"github.com/Clockoli/cli/pkg/log"
)

const Version = "0.1.0-dev"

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
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(stdout, "Clockoli CLI "+Version+"\nUsage: clockoli scan [--since RFC3339] [--harness all|codex|claude|hermes|opencode]\n       clockoli collect [--db PATH] [--harness all|codex|claude|hermes|opencode]\n       clockoli import --source PATH --destination github:ID [--complete] [--db PATH]\n       clockoli enrich [--days 30] [--limit 128] [--at RFC3339] [--db PATH]\n       clockoli match [--days 7] [--limit 512] [--at RFC3339] [--db PATH]\n       clockoli report [--days 7] [--at RFC3339] [--db PATH]\n       clockoli candidates [--days 7] [--limit 512] [--at RFC3339] [--after-ms MS --after-id HANDLE] [--db PATH]\n       clockoli explain --observation HANDLE [--db PATH]\n       clockoli decide --observation HANDLE --task HANDLE --action confirm|reject|unreject [--db PATH]\n       clockoli status [--db PATH]\n       clockoli stats [--db PATH]\n       clockoli diagnose [--db PATH]\n       clockoli attribution init --db ABSOLUTE_PATH\n       clockoli attribution index --harness codex --source PATH [--db PATH]\n       clockoli attribution import --db ABSOLUTE_PATH --directory ABSOLUTE_PATH --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID [--complete --attest-unfiltered]\n       clockoli attribution reconcile --db ABSOLUTE_PATH --directory ABSOLUTE_PATH --source ABSOLUTE_PATH [--harness codex|hermes] [--relationships ABSOLUTE_OFFLINE_JSON] --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID --complete --attest-unfiltered --provider test|codex [--codex-executable ABSOLUTE_PATH --codex-model MODEL --task-allowlist ABSOLUTE_PATH --ack-codex-read-only-risk]\n       clockoli attribution preview --db ABSOLUTE_PATH --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID\n       clockoli attribution proposals [--db PATH]\n       clockoli attribution explain --db ABSOLUTE_PATH --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID\n       clockoli attribution pending [--db PATH] [--query-stdin]\n       clockoli attribution usage [--db PATH]\n       clockoli version")
		fmt.Fprintln(stdout, "       clockoli attribution replay --snapshot PRIVATE_COPY --out NEW_DIRECTORY --from YYYY-MM-DD --to EXCLUSIVE_DATE [--zone ZONE] [--replay RECEIPTS] [--downstream-only]")
		fmt.Fprintln(stdout, "       clockoli attribution sync [--consent-history]")
		fmt.Fprintln(stdout, "       clockoli attribution bridge setup [ABSOLUTE_BRIDGE_PATH]")
		fmt.Fprintln(stdout, defaults)
		fmt.Fprintln(stdout, "       clockoli attribution calendar")
		fmt.Fprintln(stdout, "       clockoli attribution preview")
		fmt.Fprintln(stdout, "       clockoli attribution usage")
		fmt.Fprintln(stdout, "       clockoli attribution discover --harness codex|hermes --output ABSOLUTE_PRIVATE_JSON")
		fmt.Fprintln(stdout, "       clockoli attribution port-offline --activity-db ABSOLUTE_PRIVATE_SQLITE --manifest ABSOLUTE_PRIVATE_JSON --graph ABSOLUTE_PRIVATE_JSON --output NEW_PRIVATE_DIRECTORY")
		fmt.Fprintln(stdout, "       clockoli attribution port-prepare --source-map ABSOLUTE_PRIVATE_JSON --identity-key ABSOLUTE_PRIVATE_KEY --alias-key ABSOLUTE_PRIVATE_KEY --hermes-state ABSOLUTE_PRIVATE_SQLITE --manifest ABSOLUTE_PRIVATE_JSON --graph ABSOLUTE_PRIVATE_JSON --output NEW_PRIVATE_DIRECTORY")
		fmt.Fprintln(stdout, "       clockoli attribution run --db ABSOLUTE_PATH --directory ABSOLUTE_PATH --source-map ABSOLUTE_PRIVATE_JSON --identity-key ABSOLUTE_PRIVATE_KEY --alias-key ABSOLUTE_PRIVATE_KEY --hermes-state ABSOLUTE_SEALED_SQLITE --graph ABSOLUTE_PRIVATE_JSON --cache-root ABSOLUTE_PRIVATE_DIRECTORY --storage-login LOGIN --destination SCOPE --actor-kind KIND --actor-id ID --cohort-start-utc UTC --cutoff-utc UTC --complete --attest-unfiltered --provider codex --codex-executable ABSOLUTE_PATH --codex-model MODEL --reviewed-sha256 HEX_DIGEST --ack-codex-read-only-risk")
		fmt.Fprintln(stdout, "       clockoli attribution port-infer --prepared PRIVATE_PORT_DIRECTORY --codex-executable ABSOLUTE_PATH --codex-model MODEL --reviewed-sha256 HEX_DIGEST --ack-codex-read-only-risk")
		fmt.Fprintln(stdout, "       clockoli import-chatgpt --source conversations.json|EXPORT_DIRECTORY --account LOCAL_ACCOUNT [--db PATH] [--dry-run]")
		fmt.Fprintln(stdout, "       clockoli match-chatgpt --account LOCAL_ACCOUNT --from YYYY-MM-DD --to EXCLUSIVE_DATE --provider codex --ack-codex-read-only-risk [--db PATH]")
		fmt.Fprintln(stdout, "       clockoli import-chats --source EXPORT_FILE_OR_DIRECTORY --account LOCAL_ACCOUNT --from YYYY-MM-DD --to EXCLUSIVE_DATE --provider codex --ack-codex-read-only-risk [--format chatgpt|claude|gemini] [--db PATH] [--dry-run]")
		fmt.Fprintln(stdout, "       clockoli import-chats --source EXPORT_FILE_OR_DIRECTORY --account LOCAL_ACCOUNT [--format chatgpt|claude|gemini] [--db PATH] [--dry-run]")
		fmt.Fprintln(stdout, "       clockoli match-chats --account LOCAL_ACCOUNT --from YYYY-MM-DD --to EXCLUSIVE_DATE [--format all|chatgpt|claude|gemini] --provider codex --ack-codex-read-only-risk [--db PATH] (compatibility)")
		return 0
	}
	if args[0] == "version" || args[0] == "--version" {
		fmt.Fprintln(stdout, Version)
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
