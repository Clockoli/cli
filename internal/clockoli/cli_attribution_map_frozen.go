package clockoli

import (
	"context"

	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

// Frozen source-map verification never advances a progress cursor or rotates
// the backlog. The collector cursor and exact physical inputs are separately
// checked before and after publication by automaticSelectedCursors and the
// progress fingerprint; this check binds the native identity to that cursor.
func automaticFrozenSourceMap(ctx context.Context, progress *automaticProgress, inventory map[string]attributionsource.Entry) bool {
	if progress == nil || progress.store == nil {
		return false
	}
	for alias, entry := range inventory {
		if entry.Agent != "codex" && entry.Agent != "claude" {
			continue
		}
		if automaticSourceAlias(entry.Agent, entry.SourcePath) != alias || entry.NativeSessionID == "" {
			return false
		}
		var checkpoint automaticMapCheckpoint
		if automaticMapLoad(automaticMapStatePath(progress.root, entry.Agent+"\x00"+entry.SourcePath), &checkpoint) != nil || checkpoint.Native != entry.NativeSessionID {
			return false
		}
		id, err := progress.store.SourceID(entry.Agent, "jsonl", entry.SourcePath)
		if err != nil {
			return false
		}
		cursor, exists, err := progress.store.Cursor(ctx, id)
		if err != nil || !exists || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize || checkpoint.Cursor != (ai.ClockoliJSONLCursor{Offset: cursor.Offset, PrefixSHA256: cursor.Fingerprint, SourceSize: cursor.SourceSize, SourceID: cursor.SourceIdentity}) {
			return false
		}
	}
	return true
}
