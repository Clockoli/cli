package ai

import (
	"context"
	"path/filepath"
	"time"
)

// The local snapshot alone uses an indexed query and an explicit deadline.
type localHermes struct{ Hermes }

// The shared budget shape must remain available on platforms with SQLite stubs.
const aiSQLiteTimeout = 5 * time.Second

type aiSQLiteBudgetKey struct{}

type aiSQLiteBudget struct {
	bytes   int64
	spent   time.Duration
	active  bool
	timeout time.Duration
}

const hermesRecentSessionPredicate = "session_id IN (SELECT DISTINCT session_id FROM messages WHERE timestamp >= ? ORDER BY session_id)"

// Parse parses Hermes logs for AI heartbeats.
func (local localHermes) Parse(ctx context.Context) (Heartbeats, error) {
	g := local.Hermes
	stores, err := hermesStorePaths(ctx)
	if err != nil {
		return nil, err
	}
	budget, ok := ctx.Value(aiSQLiteBudgetKey{}).(*aiSQLiteBudget)
	if !ok {
		ctx = aiSQLiteBudgetContext(ctx)
		budget, _ = ctx.Value(aiSQLiteBudgetKey{}).(*aiSQLiteBudget)
	}
	beats, err := parseGenericAISQLite(ctx, genericAIProvider{
		parser: g, config: ParserConfig(g), sqliteRoots: stores,
		sqliteTables: []string{"sessions", "messages"}, sqliteEvents: hermesSQLiteEvents,
		sqliteQuery: hermesSQLiteQuery, sqliteParserVersion: 2,
	})
	if err == nil && budget != nil {
		limit := aiSQLiteTimeout
		if budget.timeout > 0 {
			limit = budget.timeout
		}
		if budget.spent >= limit {
			return beats, context.DeadlineExceeded
		}
	}
	return beats, err
}

func hermesSQLiteQuery(table, projection string, after time.Time) (string, []any) {
	if table != "messages" {
		return "SELECT " + projection + " FROM sessions WHERE 1=1", nil
	}
	if after.IsZero() {
		return "SELECT " + projection + " FROM messages WHERE 1=1", nil
	}
	cutoff := float64(after.Unix()) + float64(after.Nanosecond())/1e9
	// Do not read assistant replies, reasoning, or large tool results merely to
	// locate recent activity. User prompts and tool calls still drive heartbeats.
	query := "SELECT rowid, id, session_id, role, timestamp, CASE WHEN role = 'user' THEN content END AS content, tool_name, tool_calls FROM messages WHERE 1=1"
	// Session activity fields may lag behind messages. Scan the small
	// (session_id, timestamp) index to find every session with a recent message,
	// then fetch only its recent rows instead of scanning large message bodies.
	query += " AND " + hermesRecentSessionPredicate + " AND timestamp >= ?"
	return query, []any{cutoff, cutoff}
}

func hermesStorePaths(ctx context.Context) ([]string, error) {
	home, err := aiUserHome(ctx)
	if err != nil {
		return nil, err
	}

	root := envOrDefault("HERMES_HOME", filepath.Join(home, ".hermes"))

	stores, err := immediateChildPaths(filepath.Join(root, "profiles"), "state.db")
	if err != nil {
		return nil, err
	}

	return append([]string{filepath.Join(root, "state.db")}, stores...), nil
}
