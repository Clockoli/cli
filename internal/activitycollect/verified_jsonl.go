package activitycollect

import (
	"context"
	"errors"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// collectVerifiedJSONL skips the expensive reader only when the same physical
// version was fully read, published, and bound to this store's complete cursor.
// A missing/changed marker falls back to the existing prefix-hash reader.
func collectVerifiedJSONL(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader sourceReader) (Outcome, error) {
	return collectVerifiedPolicy(ctx, store, source, reader, false)
}

func collectVerifiedPolicy(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader sourceReader, windowed bool) (Outcome, error) {
	if store == nil || source.Harness != "claude" || source.Type != "jsonl" || reader == nil || source.Path == "" {
		return collectPhysical(ctx, store, source, reader, windowed)
	}
	id, err := store.SourceID("claude", "jsonl", source.Path)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, err
	}
	marker := store.ScopedID("claude-output-lineage-v2", id)
	_, done, err := store.ReadReconciliationCursor(ctx, marker)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "io"}, err
	}
	if done {
		return collectPhysical(ctx, store, source, reader, windowed)
	}
	_, existing, err := store.Cursor(ctx, id)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "io"}, err
	}
	out, err := collectPhysical(ctx, store, source, reader, windowed)
	if err != nil || out.Status != "complete" {
		return out, err
	}
	if err = upgradeClaudeCounters(ctx, store, source, id, existing, reader); err != nil {
		return Outcome{Status: "partial", ErrorCode: "io"}, err
	}
	return out, nil
}

// Only previously collected transcripts need enrichment. Use the native
// paged reader, and require an identical authenticated EOF before writing.
func upgradeClaudeCounters(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, id string, existing bool, reader sourceReader) error {
	c, ok, err := store.Cursor(ctx, id)
	if err != nil {
		return err
	}
	if !ok || c.Status != "complete" || c.Offset != c.SourceSize {
		return activitystore.ErrConflict
	}
	var details []activitystore.UsageEvent
	var edges []ai.LocalActivityRecord
	var cursor ai.ClockoliJSONLCursor
	for existing && cursor.Offset < c.Offset {
		page, e := reader(ctx, source, cursor)
		if e != nil && !errors.Is(e, ai.ErrClockoliJSONLBudget) {
			return e
		}
		if page.Cursor.Offset <= cursor.Offset || page.Cursor.SourceSize != c.SourceSize || page.Cursor.SourceID != c.SourceIdentity {
			return activitystore.ErrConflict
		}
		for _, v := range page.Records {
			if v.Kind == "lineage" {
				edges = append(edges, v)
			}
		}
		var b activitystore.Batch
		if err = project(store, id, "claude", page.Records, &b); err != nil {
			return err
		}
		for _, v := range b.Usage {
			if v.ScopeKind == "message" && v.ReasoningTokens != nil {
				details = append(details, v)
			}
		}
		cursor = page.Cursor
	}
	if existing && c.Offset > 0 && cursor != jsonlCursor(c) {
		return activitystore.ErrConflict
	}
	if len(edges) > 0 {
		// Stable source/offset IDs make replay after a crash idempotent.
		batch := activitystore.Batch{Source: activitystore.Source{ID: id, Harness: "claude", Type: "jsonl", CursorState: c}, Expected: &c, Outcome: activitystore.ScanOutcome{Status: "complete"}}
		if err = project(store, id, "claude", edges, &batch); err != nil {
			return err
		}
		if err = store.Apply(ctx, batch); err != nil {
			return err
		}
	}
	return store.EnrichClaudeOutput(ctx, id, c, details)
}

func collectPhysical(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader sourceReader, windowed bool) (Outcome, error) {
	if store == nil || source.Path == "" || reader == nil || source.Type != "jsonl" || source.Harness != "codex" && source.Harness != "claude" {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid local activity source")
	}
	if err := ctx.Err(); err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "unknown"}, err
	}
	version, supported := fileVersion(store, source.Path)
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, err
	}
	previous, exists, err := store.Cursor(ctx, id)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "io"}, err
	}
	_, staged, err := store.Stage(ctx, id)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "io"}, err
	}

	// A physical replacement without a full history cannot be reconciled
	// by a date-limited read. Keep the failure visible, but avoid hashing
	// exactly the same rejected replacement at every scheduler wake.
	blocked := windowed && previous.Status == "partial"
	if supported && exists && !staged && (previous.Status == "complete" || blocked) && previous.Offset == previous.SourceSize {
		cacheVersion := version
		if blocked {
			cacheVersion = rejectedReplacementVersion(store, source.Harness, version)
		}
		verified, err := store.VerifiedSourceVersion(ctx, id, previous, cacheVersion)
		if err != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, err
		}
		if verified {
			// Recheck after the database lookup: a concurrent append or rewrite
			// must fall through to the normal collector, never look complete.
			if current, ok := fileVersion(store, source.Path); ok && current == version {
				if blocked {
					return Outcome{Status: "partial", ErrorCode: "unknown"}, errWindowReplacement
				}
				return Outcome{Status: "complete"}, nil
			}
		}
	}
	if exists && !staged {
		rebound, err := recoverKnownJSONLPhysical(ctx, store, source, id, previous)
		if err != nil {
			return Outcome{Status: "partial", ErrorCode: "io"}, err
		}
		if rebound {
			// Publish the authenticated historical boundary independently.
			// The next collection uses the ordinary append path for new bytes.
			return Outcome{Status: "complete"}, nil
		}
	}
	if exists && source.Harness == "codex" {
		pathID, err := store.SourcePathID("codex", "jsonl", source.Path)
		if err != nil {
			return Outcome{Status: "partial", ErrorCode: "io"}, err
		}
		// An alias can append only to its authenticated source. It cannot
		// replace that logical source with an unrelated generation.
		windowed = windowed || pathID != id
	}
	out, readErr := collectWithReaderPolicy(ctx, store, source, reader, windowed)
	if !supported {
		return out, readErr
	}
	if windowed && !staged && errors.Is(readErr, errWindowReplacement) && previous.Offset == previous.SourceSize {
		previous.Status = "partial"
		if now, ok := fileVersion(store, source.Path); ok && now == version {
			cacheVersion := rejectedReplacementVersion(store, source.Harness, version)
			_ = store.RecordVerifiedSourceVersion(ctx, id, previous, cacheVersion)
		}
	}
	if readErr != nil || out.Status != "complete" {
		return out, readErr
	}
	current, ok := fileVersion(store, source.Path)
	if !ok || current != version {
		return out, nil // validated read, but physical version is no longer cacheable
	}
	cursor, exists, err := store.Cursor(ctx, id)
	if err != nil {
		return out, err
	}
	if exists && cursor.Status == "complete" && cursor.Offset == cursor.SourceSize {
		if err := store.RecordVerifiedSourceVersion(ctx, id, cursor, version); err != nil && !errors.Is(err, activitystore.ErrConflict) {
			return out, err
		}
	}
	return out, nil
}

// VerifiedJSONLSource is an optional fast proof for a previously collected
// complete source. A false result means the caller must validate its prefix
// against the committed cursor before using the source for matching.
func VerifiedJSONLSource(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, cursor activitystore.CursorState) (bool, error) {
	if store == nil || source.Path == "" || source.Type != "jsonl" || source.Harness != "codex" && source.Harness != "claude" || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize {
		return false, nil
	}
	version, ok := fileVersion(store, source.Path)
	if !ok {
		return false, nil
	}
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		return false, err
	}
	verified, err := store.VerifiedSourceVersion(ctx, id, cursor, version)
	if err != nil || !verified {
		return false, err
	}
	after, ok := fileVersion(store, source.Path)
	return ok && after == version, nil
}

// Older Claude collectors incorrectly cached identical physical replacements
// as rejected. Reprove those entries once without invalidating Codex proofs.
func rejectedReplacementVersion(store *activitystore.Store, harness, version string) string {
	return store.ScopedID(harness+"-recovery-rejected-v1", version)
}
