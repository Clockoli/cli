package activitycollect

import (
	"context"
	"errors"
	"os"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

var errCodexCopyUnverified = errors.New("alternate Codex path cannot be verified")

// ResolveCodexSource checks newly discovered paths against the native session
// index. Only a unique byte-identical committed prefix can claim an existing
// source. Known paths retain their current binding.
func ResolveCodexSource(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource) (string, error) {
	id, err := store.SourceID("codex", "jsonl", source.Path)
	if err != nil {
		return "", err
	}
	if _, found, err := store.Cursor(ctx, id); err != nil || found {
		return id, err
	}
	meta, err := ai.ReadLocalCodexContext(ctx, source)
	if err != nil || meta.SessionID == "" {
		return id, nil // no native session to look up; normal read owns validation
	}
	candidates, err := store.CodexSessionSources(ctx, meta.SessionID)
	if err != nil || len(candidates) == 0 {
		return id, err
	}
	identity, err := ai.JSONLPhysicalIdentity(source.Path)
	if err != nil {
		return "", err
	}
	var match *activitystore.StoredSource
	for _, candidate := range candidates {
		if err := ai.VerifyRelocatedJSONL(ctx, source.Path, jsonlCursor(candidate.Cursor), identity); err != nil {
			continue
		}
		if match != nil {
			return "", errCodexCopyUnverified
		}
		match = &candidate
	}
	if match == nil {
		return "", errCodexCopyUnverified
	}
	if err := store.RebindVerifiedCodex(ctx, match.ID, id, match.Cursor, identity, false); err != nil {
		return "", err
	}
	return match.ID, nil
}

// RankCodexSource puts the bound physical file first. A known original path
// with a new physical file is next, followed by known aliases and new paths.
func RankCodexSource(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource) int {
	id, err := store.SourceID("codex", "jsonl", source.Path)
	if err != nil {
		return 3
	}
	cursor, found, err := store.Cursor(ctx, id)
	if err != nil || !found {
		return 3
	}
	if identity, err := ai.JSONLPhysicalIdentity(source.Path); err == nil && identity == cursor.SourceIdentity {
		return 0
	}
	pathID, _ := store.SourcePathID("codex", "jsonl", source.Path)
	if id == pathID {
		return 1
	}
	return 2
}

func recoverKnownJSONLPhysical(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, id string, previous activitystore.CursorState) (bool, error) {
	if (source.Harness != "codex" && source.Harness != "claude") || previous.Generation == 0 || previous.Offset <= 0 || previous.Offset != previous.SourceSize {
		return false, nil
	}
	identity, err := ai.JSONLPhysicalIdentity(source.Path)
	if err != nil || identity == previous.SourceIdentity {
		return false, nil
	}
	// A length precheck avoids reading from files which cannot supply the
	// entire committed prefix, including stale copies and truncated logs.
	info, err := os.Lstat(source.Path)
	if err != nil || info.Size() < previous.Offset {
		return false, nil
	}
	if err := ai.VerifyRelocatedJSONL(ctx, source.Path, jsonlCursor(previous), identity); err != nil {
		return false, ctx.Err()
	}
	if source.Harness == "claude" {
		return true, store.RebindVerifiedClaude(ctx, id, previous, identity)
	}
	return true, store.RebindVerifiedCodex(ctx, id, "", previous, identity, true)
}
