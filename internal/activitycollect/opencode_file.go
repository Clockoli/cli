package activitycollect

import (
	"context"
	"errors"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// CollectOpenCodeFile reconciles a legacy per-message JSON snapshot. The file
// reader never returns an append cursor: its one record replaces the source's
// published generation atomically, including late token updates.
func CollectOpenCodeFile(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource) (Outcome, error) {
	return collectOpenCodeFileWithReader(ctx, store, source, ai.ReadLocalOpenCodeFile)
}

func CollectOpenCodeFileDateRange(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, start, end time.Time) (Outcome, error) {
	if !start.Before(end) || start.Location() != time.UTC || end.Location() != time.UTC {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid activity window")
	}
	return collectOpenCodeFileWithReaderWindow(ctx, store, source, ai.ReadLocalOpenCodeFile, start, end)
}

func collectOpenCodeFileWithReader(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader sourceReader) (Outcome, error) {
	return collectOpenCodeFileWithReaderWindow(ctx, store, source, reader, time.Time{}, time.Time{})
}

func collectOpenCodeFileWithReaderWindow(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader sourceReader, start, end time.Time) (Outcome, error) {
	invalid := Outcome{Status: "unavailable", ErrorCode: "invalid_data"}
	if store == nil || reader == nil || source.Harness != "opencode" || source.Type != "json" || source.Path == "" {
		return invalid, errors.New("invalid OpenCode file source")
	}
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		return invalid, errors.New("invalid OpenCode file source")
	}
	for attempt := 0; attempt < 5; attempt++ {
		if ctx.Err() != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, errors.New("OpenCode file collection cancelled")
		}
		old, exists, err := store.Cursor(ctx, id)
		if err != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, err
		}
		// The store holds a keyed identity and fingerprint, not the reader's
		// unkeyed physical identifier or raw file digest. Re-read this bounded
		// one-message snapshot and compare keyed values after validation.
		read, readErr := reader(ctx, source, ai.ClockoliJSONLCursor{})
		code := "io"
		if readErr == nil && (read.Partial || len(read.Records) != 1 || !sqliteIdentity(read.Cursor.SourceID) || !sqliteIdentity(read.Cursor.PrefixSHA256) || read.Cursor.Offset <= 0 || read.Cursor.Offset != read.Cursor.SourceSize || read.Records[0].Offset != 0 || read.Records[0].Timestamp.UnixMilli() <= 0 || read.Records[0].Timestamp.UnixMilli() > 253402300799999) {
			readErr = errors.New("invalid OpenCode file snapshot")
			code = "invalid_data"
		}
		if readErr == nil && ctx.Err() != nil {
			readErr = errors.New("OpenCode file collection cancelled")
		}
		if readErr != nil {
			if exists {
				out, e := markPartial(ctx, store, id, source, old, code)
				if errors.Is(e, activitystore.ErrConflict) {
					continue
				}
				if e != nil {
					return Outcome{Status: "unavailable", ErrorCode: "io"}, e
				}
				return out, errors.New("OpenCode file metadata reconciliation failed")
			}
			return Outcome{Status: "unavailable", ErrorCode: code}, errors.New("OpenCode file metadata reconciliation failed")
		}
		// Preserve previously published history outside this window. A record
		// before the pinned lower bound can finish an empty first import; a
		// future record cannot, since a later cutoff may make it eligible.
		if !start.IsZero() && (read.Records[0].Timestamp.Before(start) || !read.Records[0].Timestamp.Before(end)) {
			fingerprint := store.ScopedID("opencode-file-content", read.Cursor.PrefixSHA256)
			identity := store.ScopedID("opencode-file-identity", read.Cursor.SourceID)
			if exists {
				if old.Status == "complete" && old.Offset == read.Cursor.Offset && old.Fingerprint == fingerprint && old.SourceIdentity == identity {
					return Outcome{Status: "complete"}, nil
				}
				out, e := markPartial(ctx, store, id, source, old, "unknown")
				if errors.Is(e, activitystore.ErrConflict) {
					continue
				}
				return out, e
			}
			if !read.Records[0].Timestamp.Before(start) {
				deferred := activitystore.CursorState{Generation: 1, Offset: 0, SourceSize: read.Cursor.SourceSize, Fingerprint: fingerprint, SourceIdentity: identity, Status: "partial"}
				b := activitystore.Batch{Source: activitystore.Source{ID: id, Harness: source.Harness, Type: source.Type, CursorState: deferred}, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "unknown"}}
				if err = store.Apply(ctx, b); errors.Is(err, activitystore.ErrConflict) {
					continue
				} else if err != nil {
					return Outcome{Status: "unavailable", ErrorCode: "io"}, err
				}
				return Outcome{Status: "partial", ErrorCode: "unknown"}, nil
			}
			// No prior evidence needs preserving: fall through to an empty,
			// complete windowed first import with the verified file cursor.
		}
		b := activitystore.Batch{Source: activitystore.Source{ID: id, Harness: source.Harness, Type: source.Type}, Outcome: activitystore.ScanOutcome{Status: "complete"}}
		records := read.Records
		if !start.IsZero() {
			records = FilterActivityRange(records, start, end)
		}
		if err = projectOpenCode(store, id, records, &b); err != nil {
			if exists {
				out, e := markPartial(ctx, store, id, source, old, "invalid_data")
				if errors.Is(e, activitystore.ErrConflict) {
					continue
				}
				if e != nil {
					return Outcome{Status: "unavailable", ErrorCode: "io"}, e
				}
				return out, errors.New("OpenCode file metadata reconciliation failed")
			}
			return invalid, errors.New("OpenCode file metadata reconciliation failed")
		}
		next := activitystore.CursorState{Generation: 1, Offset: read.Cursor.Offset, SourceSize: read.Cursor.SourceSize, Fingerprint: store.ScopedID("opencode-file-content", read.Cursor.PrefixSHA256), SourceIdentity: store.ScopedID("opencode-file-identity", read.Cursor.SourceID), Status: "complete"}
		// A disappeared file can return with identical content and a reused inode.
		unchanged := exists && old.Status != "missing" && old.Fingerprint == next.Fingerprint && old.SourceIdentity == next.SourceIdentity && old.Offset == next.Offset
		if unchanged && old.Status == "complete" {
			// Earlier windowed runs could have certified this raw fingerprint
			// while publishing no record. Check the exact projected observation
			// before treating that cursor as proof of published evidence.
			r := read.Records[0]
			key := store.ScopedID("opencode-message", id, r.SessionID, r.NativeKey)
			_, published, lookupErr := store.ReconciliationObservationByID(ctx, store.ScopedID("observation", id, key))
			if lookupErr != nil {
				return Outcome{Status: "unavailable", ErrorCode: "io"}, lookupErr
			}
			unchanged = published
		}
		if exists {
			previous := old
			b.Expected = &previous
			next.Generation = old.Generation
			if !unchanged {
				next.Generation++
				b.Replace = true
			}
		}
		b.Source.CursorState = next
		if unchanged {
			b.Sessions, b.Turns, b.Observations, b.Usage = nil, nil, nil, nil
		}
		if err = store.Apply(ctx, b); errors.Is(err, activitystore.ErrConflict) {
			continue
		} else if err != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, err
		}
		if unchanged {
			return Outcome{Status: "complete"}, nil
		}
		return Outcome{Status: "complete", Observations: len(b.Observations), UsageEvents: len(b.Usage)}, nil
	}
	return Outcome{Status: "partial", ErrorCode: "io"}, activitystore.ErrConflict
}
