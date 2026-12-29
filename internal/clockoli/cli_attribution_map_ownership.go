package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

// Read at most the committed byte count plus one EOF probe. A growing file
// cannot turn a stat-based budget into an unbounded full-file hash.
func automaticHashSourceBounded(ctx context.Context, path string, size int64) (string, error) {
	return hashSelectedExtent(ctx, path, size, true)
}
func hashSelectedExtent(ctx context.Context, path string, size int64, requireEOF bool) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 64<<10)
	for remaining := size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		amount := int64(len(buf))
		if remaining < amount {
			amount = remaining
		}
		n, err := io.ReadFull(f, buf[:int(amount)])
		if err != nil {
			return "", err
		}
		_, _ = h.Write(buf[:n])
		remaining -= int64(n)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !requireEOF {
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	var extra [1]byte
	n, err := f.Read(extra[:])
	if n != 0 || !errors.Is(err, io.EOF) {
		return "", errAutomaticSourceMap
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Verification fallback is charged before reading and fails closed when a
// source changed during the read. A growing file cannot exceed the budget.
func automaticVerifiedJSONLHash(ctx context.Context, path string, size int64, fingerprint string, remaining *int64) bool {
	if ctx.Err() != nil || remaining == nil || size < 0 || size > *remaining {
		return false
	}
	before, err := os.Stat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() != size {
		return false
	}
	*remaining -= size
	digest, hashErr := automaticHashSourceBounded(ctx, path, size)
	after, afterErr := os.Stat(path)
	return hashErr == nil && afterErr == nil && os.SameFile(before, after) &&
		before.Size() == after.Size() && before.ModTime().Equal(after.ModTime()) &&
		digest == fingerprint && ctx.Err() == nil
}

// A map batch alone cannot establish unique Claude session ownership: another
// physical file may have been completed earlier or deferred by the selection
// cap. Admit a Claude entry only after all allowed physical files have current,
// checked native identities. Unknown ownership defers Claude, never Codex.
func automaticFilterClaudeNativeOwnership(ctx context.Context, progress *automaticProgress, allowed map[string]bool, inventory map[string]attributionsource.Entry) (map[string]attributionsource.Entry, bool, error) {
	if progress == nil || progress.store == nil || allowed == nil {
		return nil, false, errAutomaticSourceMap
	}
	filtered := make(map[string]attributionsource.Entry, len(inventory))
	for alias, entry := range inventory {
		filtered[alias] = entry
		if entry.Agent == "claude" && !allowed["claude\x00"+entry.SourcePath] {
			return nil, false, errAutomaticSourceMap
		}
	}
	counts := map[string]int{}
	byPath := map[string]string{}
	unknown := false
	checked := 0

	knownPaths := map[string]bool{}
	for key, enabled := range allowed {
		if !enabled || !strings.HasPrefix(key, "claude\x00") {
			continue
		}
		checked++
		if checked > 4096 || ctx.Err() != nil {
			unknown = true
			break
		}
		path := strings.TrimPrefix(key, "claude\x00")
		if !filepath.IsAbs(path) {
			return nil, false, errAutomaticSourceMap
		}
		knownPaths[path] = true
		checkpointPath := automaticMapStatePath(progress.root, key)
		if _, err := os.Lstat(checkpointPath); errors.Is(err, os.ErrNotExist) {
			unknown = true
			continue
		} else if err != nil {
			return nil, false, errAutomaticSourceMap
		}
		var checkpoint automaticMapCheckpoint
		if err := automaticMapLoad(checkpointPath, &checkpoint); err != nil {
			return nil, false, errAutomaticSourceMap
		}
		if !checkpoint.IdentityChecked {
			unknown = true
			continue
		}
		if !automaticMapCheckpointValid("claude", checkpoint) {
			return nil, false, errAutomaticSourceMap
		}
		source := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
		id, err := progress.store.SourceID(source.Harness, source.Type, path)
		if err != nil {
			return nil, false, errAutomaticSourceMap
		}
		cursor, exists, err := progress.store.Cursor(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				unknown = true
				break
			}
			return nil, false, errAutomaticSourceMap
		}
		if !exists || cursor.Status != "complete" || checkpoint.Cursor != (ai.ClockoliJSONLCursor{Offset: cursor.Offset, PrefixSHA256: cursor.Fingerprint, SourceSize: cursor.SourceSize, SourceID: cursor.SourceIdentity}) {
			unknown = true
			continue
		}
		verified, err := activitycollect.VerifiedJSONLSource(ctx, progress.store, source, cursor)
		if err != nil {
			if ctx.Err() != nil {
				unknown = true
				break
			}
			return nil, false, errAutomaticSourceMap
		}
		if !verified {
			remainingHashBytes := cursor.SourceSize
			if !automaticVerifiedJSONLHash(ctx, path, cursor.SourceSize, cursor.Fingerprint, &remainingHashBytes) {
				unknown = true
				continue
			}
		}
		if checkpoint.SessionSeed != "" {
			counts[checkpoint.SessionSeed]++
		}
		byPath[path] = checkpoint.SessionSeed
	}
	// A source excluded by the collector's complete-cursor filter still has
	// unknown native ownership. It must not be invisible to this check.
	discovered, discoverErr := ai.LocalClaudeSources(ctx)
	if discoverErr != nil {
		if ctx.Err() != nil {
			unknown = true
		} else {
			return nil, false, errAutomaticSourceMap
		}
	} else {
		if len(discovered) != len(knownPaths) {
			unknown = true
		}
		for _, source := range discovered {
			if !knownPaths[source.Path] {
				unknown = true
				break
			}
		}
	}
	blocked := unknown
	for _, count := range counts {
		if count > 1 {
			blocked = true
		}
	}
	for alias, entry := range filtered {
		if entry.Agent == "claude" && (unknown || byPath[entry.SourcePath] != entry.NativeSessionID || counts[entry.NativeSessionID] != 1) {
			delete(filtered, alias)
		}
	}
	return filtered, blocked, nil
}
