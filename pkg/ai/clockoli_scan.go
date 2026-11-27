package ai

import (
	"context"
	"time"

	"github.com/Clockoli/cli/pkg/ini"
)

// LocalScan invokes the upstream parsers directly, not WithAISync or the
// WakaTime command pipeline. Cursor state belongs to the supplied directory.
func LocalScan(ctx context.Context, name, cacheDir string, since time.Time) (Heartbeats, error) {
	ctx = ini.WithResourcesDir(ctx, cacheDir)
	ctx = aiSQLiteBudgetContext(ctx)
	if name == "hermes" {
		// A large local history needs longer than the incremental sync budget.
		ctx = aiSQLiteBudgetWithTimeout(ctx, 15*time.Second)
	}
	ctx = context.WithValue(ctx, wslHomesKey{}, wslHomes(ctx))
	config := ParserConfig{After: since, FallbackUserAgent: "clockoli/0.1"}
	var parser Parser
	switch name {
	case "codex":
		parser = Codex(config)
	case "claude":
		config.fullTranscript = true
		parser = Claude(config)
	case "hermes":
		parser = Hermes(config)
	case "opencode":
		parser = newCheckpointOpenCode(config)
	default:
		return nil, ErrUnknownLocalHarness
	}
	// No panic-reporting callback: never submit diagnostics to WakaTime.
	return parseHeartbeats(ctx, parser, nil)
}
