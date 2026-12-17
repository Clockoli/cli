package ai

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Clockoli/cli/pkg/heartbeat"
	"github.com/Clockoli/cli/pkg/log"
)

// LocalScan alone needs complete sessions. Reuse upstream types, discovery,
// tool and token conversion. The ordinary WakaTime reader keeps its tail limit.
type localClaude struct{ Claude }

func (local localClaude) Parse(ctx context.Context) (Heartbeats, error) {
	g := local.Claude
	logger := log.Extract(ctx)

	transcripts, err := g.transcriptPaths(ctx)
	if err != nil {
		return nil, err
	}

	if len(transcripts) == 0 {
		return Heartbeats{}, nil
	}

	logger.Debugf("Found %d transcript logs modified after %s for %s", len(transcripts), g.After, g.Name())

	subscriptionPlan := g.subscriptionPlan(ctx)

	var heartbeats Heartbeats

	for _, transcript := range transcripts {
		parsed, err := parseCheckpointSource(ParserConfig(g), transcript, func() (Heartbeats, error) {
			return g.localTranscript(ctx, transcript)
		})
		if err != nil {
			logger.Warnf("failed parsing claude transcript %q: %s", transcript, err)
			continue
		}

		heartbeats = append(heartbeats, parsed...)
	}

	return claudeApplySubscriptionPlan(heartbeats, subscriptionPlan), nil
}

// A single oversized tool result must not hide the rest of a transcript.
// Discard only that line, without ever buffering more than the line limit.
func claudeReadBoundedLine(ctx context.Context, reader *bufio.Reader, limit int) ([]byte, bool, error) {
	var line []byte
	tooLong := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		fragment, more, err := reader.ReadLine()
		if err != nil {
			return nil, false, err
		}
		if !tooLong {
			if len(line)+len(fragment) >= limit {
				tooLong = true
				line = nil
			} else {
				line = append(line, fragment...)
			}
		}
		if !more {
			return line, tooLong, nil
		}
	}
}

func (g Claude) localTranscript(ctx context.Context, transcript string) (Heartbeats, error) {
	logger := log.Extract(ctx)
	fh, err := os.Open(filepath.Clean(transcript))
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	reader := bufio.NewReaderSize(fh, 64*1024)
	var (
		heartbeats Heartbeats
		tokens     heartbeat.AITokens
		lastMsg    claudeLastMessage
	)

	claudeVersion := ""
	model := ""
	complexity := ""
	cwd := ""
	cwdFromTranscript := false
	ideSession := false
	sessionID := g.sessionIDFromPath(transcript)
	sessionEntity := appHeartbeatEntity("Claude", transcript)

	for {
		line, skipped, err := claudeReadBoundedLine(ctx, reader, 16<<20)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("local transcript: %w", err)
		}
		if skipped {
			logger.Warnf("skipped oversized claude transcript line from %q", transcript)
			continue
		}
		if len(line) == 0 {
			continue
		}
		var logLine claudeLogLine
		if err := claudeJSONUnmarshal(line, &logLine); err != nil {
			logger.Warnf("failed parsing claude transcript line from %q: %s", transcript, err)

			continue
		}

		if logLine.Version != "" {
			claudeVersion = logLine.Version
		}

		if logLine.Message != nil {
			model = firstNonEmptyString(logLine.Message.Model, model)
			complexity = firstNonEmptyString(logLine.Message.Effort, complexity)
		}

		if logLine.SessionID != "" {
			sessionID = logLine.SessionID
		}

		if lineCwd := g.projectPath(logLine, !cwdFromTranscript); lineCwd != "" {
			cwd = lineCwd
			cwdFromTranscript = logLine.Cwd != nil && *logLine.Cwd != ""
		}

		if claudeHasIDEContext(logLine) {
			ideSession = true
		}

		tokens = g.claudeTokenCounts(logLine, tokens, &lastMsg)

		if logLine.Timestamp.IsZero() {
			continue
		}

		if !timestampAtOrAfterCutoff(logLine.Timestamp, ParserConfig(g).sessionAfter(sessionID)) {
			tokens = g.advanceTokens(tokens)
			continue
		}

		parsed := g.claudeHeartbeats(
			logLine,
			sessionEntity,
			sessionID,
			claudeVersion,
			model,
			complexity,
			cwd,
			cwdFromTranscript,
			ideSession,
			tokens,
		)
		if len(parsed) == 0 && logLine.Message != nil &&
			logLine.Message.Usage != nil && g.hasTokenDelta(tokens) {
			parsed = append(parsed, g.newHeartbeat(
				nil, sessionID, g.tokensForFirstHeartbeat(true, tokens), sessionEntity,
				heartbeat.AppType, heartbeat.PointerTo(false), cwd,
				heartbeatTimestamp(logLine.Timestamp),
				g.userAgent(sessionEntity, claudeVersion, model, complexity, ideSession),
			))
		}
		if len(parsed) == 0 {
			if g.shouldAdvanceTokensForNoopToolResult(logLine.ToolUseResult) {
				tokens = g.advanceTokens(tokens)
			}

			continue
		}

		tokens = g.advanceTokens(tokens)

		heartbeats = append(heartbeats, parsed...)
	}

	return translateWSLHeartbeats(transcript, heartbeats), nil
}
