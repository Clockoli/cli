package clockoli

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

// A complete native-reader EOF with no parser-backed session has no eligible
// activity to offer to inference. Complete that exact source context without
// inventing an identity or publishing a matching decision. A future append or
// rewrite invalidates the collector cursor and therefore the marker name.
func automaticEmptySourceMapEntries(ctx context.Context, progress *automaticProgress, allowed map[string]bool) (map[string]attributionsource.Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result := map[string]attributionsource.Entry{}

	if progress == nil || progress.store == nil {
		return result, nil
	}
	for key := range allowed {
		parts := strings.SplitN(key, "\x00", 2)
		if len(parts) != 2 || parts[0] != "codex" && parts[0] != "claude" {
			continue
		}
		source := ai.LocalActivitySource{Harness: parts[0], Type: "jsonl", Path: parts[1]}
		path := automaticMapStatePath(progress.root, key)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, errAutomaticSourceMap
		}
		var checkpoint automaticMapCheckpoint
		if err := automaticMapLoad(path, &checkpoint); err != nil {
			return nil, err
		}
		// A pre-upgrade Claude EOF did not verify metadata-only native IDs.
		// The capped selector may not have visited it for replay this run.
		if source.Harness == "claude" && !checkpoint.IdentityChecked {
			continue
		}
		if source.Harness == "claude" && !automaticMapCheckpointValid(source.Harness, checkpoint) {
			return nil, errAutomaticSourceMap
		}
		if checkpoint.Native != "" || checkpoint.Cursor.PrefixSHA256 == "" || checkpoint.Cursor.Offset != checkpoint.Cursor.SourceSize {
			continue
		}
		id, err := progress.store.SourceID(source.Harness, source.Type, source.Path)
		if err != nil {
			return nil, err
		}
		cursor, exists, err := progress.store.Cursor(ctx, id)
		if err != nil {
			return nil, err
		}
		if !exists || cursor.Status != "complete" || checkpoint.Cursor != (ai.ClockoliJSONLCursor{Offset: cursor.Offset, PrefixSHA256: cursor.Fingerprint, SourceSize: cursor.SourceSize, SourceID: cursor.SourceIdentity}) {
			continue
		}
		verified, err := activitycollect.VerifiedJSONLSource(ctx, progress.store, source, cursor)
		if err != nil {
			return nil, err
		}
		if !verified {
			remainingHashBytes := cursor.SourceSize
			if !automaticVerifiedJSONLHash(ctx, source.Path, cursor.SourceSize, cursor.Fingerprint, &remainingHashBytes) {
				return nil, errAutomaticSourceMap
			}
		}
		entry := attributionsource.Entry{Agent: source.Harness, SourcePath: source.Path}
		finished, err := progress.done(entry)
		if err != nil {
			return nil, err
		}
		if !finished {
			result[automaticSourceAlias(source.Harness, source.Path)] = entry
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
