// Package activitycollect coordinates stable JSONL metadata with atomic store updates.
// It never persists source paths, transcript content, or provider-native IDs.
package activitycollect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitysegment"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// Outcome is safe to show to users: it contains no source identity or content.
// Counts are committed row events, not exact deduplicated token or time totals.
type Outcome struct {
	AdvancedBytes, CommittedBytes, UnreadBytes int64  `json:"-"`
	Status                                     string `json:"status"` // complete, partial, unavailable
	ErrorCode                                  string `json:"error_code,omitempty"`
	Observations                               int    `json:"observations"`
	UsageEvents                                int    `json:"usage_events"`
}

type sourceReader func(context.Context, ai.LocalActivitySource, ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error)

// ReconcileOutcome counts previously stored sources newly marked missing.
type ReconcileOutcome struct {
	Missing int `json:"missing"`
}

// ReconcileMissing must be called only after successful, exhaustive discovery
// for the named harness. A discovery error is not an empty discovery result.
// Missing sources retain their generation, cursor, observations and usage.
func ReconcileMissing(ctx context.Context, store *activitystore.Store, harness string, discovered []ai.LocalActivitySource) (ReconcileOutcome, error) {
	return reconcileMissingWithHook(ctx, store, harness, discovered, nil)
}

func reconcileMissingWithHook(ctx context.Context, store *activitystore.Store, harness string, discovered []ai.LocalActivitySource, beforeApply func()) (ReconcileOutcome, error) {
	var result ReconcileOutcome
	if store == nil || (harness != "codex" && harness != "claude" && harness != "hermes" && harness != "opencode" && !ai.GenericFormat(harness, "")) {
		return result, errors.New("invalid reconciliation harness")
	}
	validSourceType := func(typ string) bool {
		if harness == "opencode" {
			return typ == "sqlite" || typ == "json"
		}
		if ai.GenericFormat(harness, "") {
			return ai.GenericFormat(harness, typ)
		}
		if harness == "hermes" {
			return typ == "sqlite"
		}
		return typ == "jsonl"
	}
	found := make(map[string]bool, len(discovered))
	for _, source := range discovered {
		if source.Harness != harness || !validSourceType(source.Type) || source.Path == "" {
			return result, errors.New("invalid discovered source")
		}
		id, err := store.SourceID(source.Harness, source.Type, source.Path)
		if err != nil {
			return result, err
		}
		found[id] = true
	}
	stored, err := store.StoredSources(ctx, harness)
	if err != nil {
		return result, err
	}
	for _, source := range stored {
		if !validSourceType(source.Type) {
			return result, errors.New("unsupported stored activity source type")
		}
		if found[source.ID] {
			continue
		}
		for attempt := 0; attempt < 5; attempt++ {
			previous, exists, err := store.Cursor(ctx, source.ID)
			if err != nil {
				return result, err
			}
			if !exists {
				break
			}
			if previous.Status == "missing" {
				stage, staged, err := store.Stage(ctx, source.ID)
				if err != nil {
					return result, err
				}
				if !staged {
					break
				}
				if beforeApply != nil {
					beforeApply()
				}
				err = store.DiscardStage(ctx, stage)
				if errors.Is(err, activitystore.ErrConflict) {
					if attempt == 4 {
						return result, err
					}
					continue
				}
				if err != nil {
					return result, err
				}
				break
			}
			missing := previous
			missing.Status = "missing"
			if beforeApply != nil {
				beforeApply()
			}
			err = store.Apply(ctx, activitystore.Batch{
				Source:   activitystore.Source{ID: source.ID, Harness: harness, Type: source.Type, CursorState: missing},
				Expected: &previous,
				Outcome:  activitystore.ScanOutcome{Status: "missing"},
			})
			if errors.Is(err, activitystore.ErrConflict) {
				if attempt == 4 {
					return result, err
				}
				continue
			}
			if err != nil {
				return result, err
			}
			result.Missing++
			break
		}
	}
	return result, nil
}

// Collect reads one discovered local source; discovery failures must be reported
// by the caller, never interpreted as missing sources. An unstable read cannot
// advance the cursor. Stable partial prefixes (including budget stops) are
// committed in one CAS batch; an incomplete reset retains the old generation.
func Collect(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource) (Outcome, error) {
	if source.Harness == "codex" && source.Type == "jsonl" {
		return collectVerifiedJSONL(ctx, store, source, ai.ReadLocalCodexSource)
	}
	if source.Harness == "claude" && source.Type == "jsonl" {
		return collectVerifiedJSONL(ctx, store, source, ai.ReadLocalClaudeSource)
	}
	return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("unsupported local activity source")
}

// CollectDateRange restricts persisted observations by native activity time,
// while retaining authenticated physical cursors for subsequent catch-up.
var errWindowReplacement = errors.New("JSONL window cannot reconcile previously published evidence")

func CollectDateRange(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, start, end time.Time) (Outcome, error) {
	if !start.Before(end) || start.Location() != time.UTC || end.Location() != time.UTC {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid activity window")
	}
	var reader sourceReader
	switch source.Harness {
	case "codex":
		reader = ai.ReadLocalCodexSource
	case "claude":
		reader = ai.ReadLocalClaudeSource
	default:
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("unsupported activity source")
	}
	filtered := func(ctx context.Context, source ai.LocalActivitySource, cursor ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		read, err := reader(ctx, source, cursor)
		if read.Cursor.PrefixSHA256 != "" {
			for _, record := range read.Records {
				if !record.Timestamp.Before(end) {
					// A timestamp beyond this cutoff is still native evidence. Do not
					// publish a physical cursor past it: the next window must replay
					// this bounded batch. Defer the whole batch rather than publish
					// a misleading complete prefix with missing observations.
					read.Records = nil
					read.Partial = true
					if read.Reset || cursor == (ai.ClockoliJSONLCursor{}) {
						empty := sha256.Sum256(nil)
						read.Cursor.Offset = 0
						read.Cursor.PrefixSHA256 = hex.EncodeToString(empty[:])
					} else {
						read.Cursor = cursor
					}
					break
				}
			}
		}
		read.Records = FilterActivityRange(read.Records, start, end)
		return read, err
	}
	// A windowed cursor advances past a timestamp only after it is eligible.
	// Preserve the same physical proof used by selection and unwindowed reads.
	return collectVerifiedPolicy(ctx, store, source, filtered, true)
}

// FilterActivityRange keeps the reader's native offsets and ordinals intact.
func FilterActivityRange(records []ai.LocalActivityRecord, start, end time.Time) []ai.LocalActivityRecord {
	selected := make([]ai.LocalActivityRecord, 0, len(records))
	for _, record := range records {
		if !record.Timestamp.Before(start) && record.Timestamp.Before(end) {
			selected = append(selected, record)
		}
	}
	return selected
}

func collectWithReader(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader sourceReader) (Outcome, error) {
	return collectWithReaderPolicy(ctx, store, source, reader, false)
}

func collectWithReaderPolicy(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, reader sourceReader, windowed bool) (Outcome, error) {
	if store == nil || source.Path == "" || reader == nil || source.Type != "jsonl" || (source.Harness != "codex" && source.Harness != "claude") {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid local activity source")
	}
	sourceID, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, err
	}
	for attempt := 0; attempt < 5; attempt++ {
		if err = ctx.Err(); err != nil {
			return Outcome{Status: "unavailable", ErrorCode: "unknown"}, err
		}
		previous, exists, e := store.Cursor(ctx, sourceID)
		if e != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, e
		}
		stage, staged, e := store.Stage(ctx, sourceID)
		if e != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, e
		}
		if staged && stage.Base != previous {
			if e = store.DiscardStage(ctx, stage); errors.Is(e, activitystore.ErrConflict) {
				continue
			} else if e != nil {
				return Outcome{Status: "unavailable", ErrorCode: "io"}, e
			}
			staged = false
		}
		// A stage may contain only the selected window, or have been created by
		// an earlier unwindowed run. Neither can safely replace the published
		// generation in a windowed collection.
		if windowed && staged {
			return Outcome{Status: "partial", ErrorCode: "unknown"}, errors.New("JSONL window cannot reconcile staged replacement")
		}
		prior := ai.ClockoliJSONLCursor{}
		if exists {
			prior = jsonlCursor(previous)
		}
		// A complete stage can survive a crash between EOF validation and
		// promotion. Validate the source again before publishing it.
		if staged && stage.EOF {
			if stableStageEOF(ctx, source, reader, jsonlCursor(stage.Cursor)) {
				promoted, promoteErr := promoteWithCounts(ctx, store, stage)
				if errors.Is(promoteErr, activitystore.ErrConflict) {
					continue
				}
				return promoted, promoteErr
			}
			// Restart atomically below, never advance a complete stage.
		} else if staged {
			prior = jsonlCursor(stage.Cursor)
		}
		read, readErr := reader(ai.WithClockoliJSONLAppend(ctx), source, prior)
		// A zero cursor after an error is not proof of a stable read. In particular,
		// cancellation and source replacement invalidate all staged observations.
		if readErr != nil && read.Cursor == (ai.ClockoliJSONLCursor{}) {
			if staged {
				return Outcome{Status: "partial", ErrorCode: failureCode(readErr)}, readErr
			}
			// A concurrent write can invalidate the attempted read even when every
			// committed byte remains intact. Retry once, then independently authenticate
			// the old EOF before keeping it visible. Never trust a failed reader's cursor.
			if exists && source.Harness == "codex" && failureCode(readErr) == "io" && previous.Status == "complete" && previous.Offset > 0 && previous.Offset == previous.SourceSize && previous.SourceIdentity != "" {
				if attempt == 0 && ctx.Err() == nil {
					continue
				}
				if codexPrefixIntact(ctx, source.Path, prior) {
					return deferredJSONLAppend(ctx, store, sourceID, source.Harness, previous, "io", readErr)
				}
			}
			if exists {
				out, applyErr := markPartial(ctx, store, sourceID, source, previous, failureCode(readErr))
				if errors.Is(applyErr, activitystore.ErrConflict) {
					continue
				}
				if applyErr != nil {
					return Outcome{Status: "unavailable", ErrorCode: "io"}, applyErr
				}
				return out, readErr
			}
			return Outcome{Status: "unavailable", ErrorCode: failureCode(readErr)}, readErr
		}
		if read.Cursor.PrefixSHA256 == "" || read.Cursor.Offset < 0 || read.Cursor.SourceSize < read.Cursor.Offset {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, errors.New("unstable local activity cursor")
		}
		if windowed && exists && read.Reset {
			out, applyErr := markPartial(ctx, store, sourceID, source, previous, "unknown")
			if errors.Is(applyErr, activitystore.ErrConflict) {
				continue
			}
			if applyErr != nil {
				return Outcome{Status: "unavailable", ErrorCode: "io"}, applyErr
			}
			return out, errWindowReplacement
		}
		status := "complete"
		code := ""
		if read.Partial || readErr != nil {
			status = "partial"
			code = failureCode(readErr)
			if readErr == nil && read.Cursor.Offset < read.Cursor.SourceSize {
				code = "record_incomplete"
			}
		}
		var expected *activitystore.CursorState
		if exists {
			copy := previous
			expected = &copy
		}
		// A replacement stays private across bounded reads. The base remains
		// published while only the staged accepted prefix advances.
		if staged && !read.Reset && stage.EOF {
			if e = store.DiscardStage(ctx, stage); errors.Is(e, activitystore.ErrConflict) {
				continue
			}
			if e != nil {
				return Outcome{Status: "unavailable", ErrorCode: "io"}, e
			}
			staged = false
		}
		if exists && (staged || (read.Reset && status != "complete")) {
			if status == "complete" && !stableStageEOF(ctx, source, reader, read.Cursor) {
				status, code = "partial", "io"
				readErr = errors.New("local activity source changed before promotion")
			}
			next := activitystore.Source{ID: sourceID, Harness: source.Harness, Type: source.Type,
				CursorState: activitystore.CursorState{Generation: previous.Generation + 1, Offset: read.Cursor.Offset,
					Fingerprint: read.Cursor.PrefixSHA256, Status: status, SourceSize: read.Cursor.SourceSize, SourceIdentity: read.Cursor.SourceID}}
			batch := activitystore.Batch{Source: next, Outcome: activitystore.ScanOutcome{Status: status, ErrorCode: partialCode(code)}}
			if status == "complete" {
				batch.Outcome.ErrorCode = ""
			} else {
				batch.Outcome.ErrorCount = 1
			}
			if err = project(store, sourceID, source.Harness, read.Records, &batch); err != nil {
				return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, err
			}
			write := activitystore.StageBatch{Base: previous, Batch: batch, EOF: status == "complete"}
			if staged {
				write.Expected = &stage
			}
			if !staged || read.Reset {
				e = store.RestartStage(ctx, write)
			} else {
				e = store.AdvanceStage(ctx, write)
			}
			if errors.Is(e, activitystore.ErrConflict) {
				continue
			}
			if e != nil {
				return Outcome{Status: "unavailable", ErrorCode: "io"}, e
			}
			if status == "complete" {
				current, ok, stageErr := store.Stage(ctx, sourceID)
				if stageErr != nil || !ok {
					return Outcome{Status: "unavailable", ErrorCode: "io"}, errors.New("stage unavailable")
				}
				if !stableStageEOF(ctx, source, reader, read.Cursor) {
					return Outcome{Status: "partial", ErrorCode: "io"}, errors.New("local activity source changed before promotion")
				}
				promoted, promoteErr := promoteWithCounts(ctx, store, current)
				if errors.Is(promoteErr, activitystore.ErrConflict) {
					continue
				}
				return promoted, promoteErr
			}
			return Outcome{Status: "partial", ErrorCode: code}, readErr
		}
		generation := int64(1)
		replace := false
		if exists {
			generation = previous.Generation
			if read.Reset {
				generation++
				replace = true
			}
		}
		next := activitystore.Source{ID: sourceID, Harness: source.Harness, Type: source.Type, CursorState: activitystore.CursorState{Generation: generation, Offset: read.Cursor.Offset, Fingerprint: read.Cursor.PrefixSHA256, Status: status, SourceSize: read.Cursor.SourceSize, SourceIdentity: read.Cursor.SourceID}}
		batch := activitystore.Batch{Source: next, Expected: expected, Replace: replace, Outcome: activitystore.ScanOutcome{Status: status, ErrorCode: code}}
		if status == "partial" {
			batch.Outcome.ErrorCount = 1
			batch.Outcome.ErrorCode = partialCode(code)
		}
		if err = project(store, sourceID, source.Harness, read.Records, &batch); err != nil {
			return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, err
		}
		// Preparation can observe another append after scheduled collection.
		// The exact same proof is required in both paths. The date window only
		// controls the rows collected, never the validity of a prior prefix.
		// A partial last line adds no evidence. Keep the prior complete cursor,
		// record the failed scan independently and retry this suffix on the next wake.
		if exists && !replace && status == "partial" && previous.Status == "complete" && previous.Offset == previous.SourceSize && previous.SourceIdentity != "" && previous.SourceIdentity == next.SourceIdentity && previous.Offset == next.Offset && previous.Fingerprint == next.Fingerprint && len(read.Records) == 0 {
			out, err := deferredJSONLAppend(ctx, store, sourceID, source.Harness, previous, code, readErr)
			if err == nil {
				out.CommittedBytes = next.Offset
				out.UnreadBytes = next.SourceSize - next.Offset
			}
			return out, err
		}
		// A budget stop or a partial final line leaves a committed record
		// boundary. The scan outcome remains partial, with no EOF cache entry.
		// Only a verified continuation uses append provenance.
		if !replace && status == "partial" && next.Offset > 0 && next.SourceIdentity != "" &&
			(readErr == nil || errors.Is(readErr, ai.ErrClockoliJSONLBudget)) {
			batch.Source.Status = "complete"
			batch.Source.SourceSize = next.Offset
		}
		if !replace && exists && (previous.Status == "complete" || previous.Status == "partial") &&
			previous.SourceIdentity != "" && next.SourceIdentity == previous.SourceIdentity &&
			previous.Offset == previous.SourceSize && batch.Source.Status == "complete" &&
			batch.Source.Offset == batch.Source.SourceSize && next.Offset > previous.Offset {
			e = store.ApplyVerifiedJSONLAppend(ctx, batch)
		} else {
			e = store.Apply(ctx, batch)
		}
		if errors.Is(e, activitystore.ErrConflict) {
			continue
		}
		if e != nil {
			return Outcome{Status: "unavailable", ErrorCode: "io"}, e
		}
		out := Outcome{Status: status, ErrorCode: code, Observations: len(batch.Observations), UsageEvents: len(batch.Usage)}
		if batch.Source.Status == "complete" {
			out.AdvancedBytes = max(0, next.Offset-previous.Offset)
			out.CommittedBytes = next.Offset
			out.UnreadBytes = max(0, next.SourceSize-next.Offset)
		}
		return out, readErr
	}
	return Outcome{Status: "unavailable", ErrorCode: "unknown"}, activitystore.ErrConflict
}

// Counts are private until the exact counted stage revision is promoted.
func promoteWithCounts(ctx context.Context, store *activitystore.Store, stage activitystore.StagedReplacement) (Outcome, error) {
	return promoteWithCountsWithHook(ctx, store, stage, nil)
}

func promoteWithCountsWithHook(ctx context.Context, store *activitystore.Store, stage activitystore.StagedReplacement, beforePromote func()) (Outcome, error) {
	observations, usage, err := store.StageCounts(ctx, stage)
	if err != nil {
		return promotionFailure(err), err
	}
	if beforePromote != nil {
		beforePromote()
	}
	if err = store.PromoteStage(ctx, stage); err != nil {
		return promotionFailure(err), err
	}
	return Outcome{Status: "complete", Observations: observations, UsageEvents: usage}, nil
}

func promotionFailure(err error) Outcome {
	if errors.Is(err, activitystore.ErrConflict) {
		return Outcome{Status: "partial", ErrorCode: "unknown"}
	}
	return Outcome{Status: "partial", ErrorCode: "io"}
}

func jsonlCursor(c activitystore.CursorState) ai.ClockoliJSONLCursor {
	return ai.ClockoliJSONLCursor{Offset: c.Offset, PrefixSHA256: c.Fingerprint, SourceSize: c.SourceSize, SourceID: c.SourceIdentity}
}

// Re-reading from the accepted cursor checks both prefix identity and actual
// EOF. A newly appended complete line or an incomplete tail is not EOF.
func stableStageEOF(ctx context.Context, source ai.LocalActivitySource, reader sourceReader, cursor ai.ClockoliJSONLCursor) bool {
	if cursor.Offset != cursor.SourceSize || ctx.Err() != nil {
		return false
	}
	check, err := reader(ctx, source, cursor)
	return err == nil && !check.Reset && !check.Partial && len(check.Records) == 0 && check.Cursor == cursor
}

func codexPrefixIntact(ctx context.Context, path string, prior ai.ClockoliJSONLCursor) bool {
	// The ordinary JSONL reader validates physical identity, checks SHA-256,
	// then checks the handle, current path and observed bytes again on exit.
	// Stop before accepting even the first new line.
	if prior.SourceID == "" || prior.Offset <= 0 || prior.Offset != prior.SourceSize {
		return false
	}
	result, err := ai.ReadClockoliJSONLSource(ctx, path, prior, func(int64, bool, []byte) error { return ai.ErrClockoliJSONLBudget })
	return (err == nil || errors.Is(err, ai.ErrClockoliJSONLBudget)) && !result.Reset && result.Cursor.SourceID == prior.SourceID && result.Cursor.Offset == prior.Offset && result.Cursor.PrefixSHA256 == prior.PrefixSHA256 && result.Cursor.SourceSize >= prior.Offset
}

func deferredJSONLAppend(ctx context.Context, store *activitystore.Store, id, harness string, previous activitystore.CursorState, code string, readErr error) (Outcome, error) {
	out := Outcome{Status: "partial", ErrorCode: code}
	err := store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: id, Harness: harness, Type: "jsonl", CursorState: previous}, Expected: &previous, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: partialCode(code)}})
	if err != nil {
		return out, err
	}
	return out, readErr
}

func markPartial(ctx context.Context, store *activitystore.Store, id string, source ai.LocalActivitySource, previous activitystore.CursorState, code string) (Outcome, error) {
	oldSource := activitystore.Source{ID: id, Harness: source.Harness, Type: source.Type, CursorState: previous}
	oldSource.Status = "partial"
	err := store.Apply(ctx, activitystore.Batch{Source: oldSource, Expected: &previous, Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: partialCode(code)}})
	return Outcome{Status: "partial", ErrorCode: code}, err
}

func partialCode(code string) string {
	// Store error-code allowlist predates budget stops. Keep the public outcome
	// distinct, but never persist this as a parse or invalid-data error.
	if code == "budget" || code == "record_incomplete" {
		return "unknown"
	}
	if code == "" {
		return "unknown"
	}
	return code
}
func failureCode(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ai.ErrClockoliJSONLBudget) {
		return "budget"
	}
	if errors.Is(err, ai.ErrClockoliJSONLCallback) || errors.Is(err, ai.ErrClockoliJSONLLineTooLong) {
		return "parse"
	}
	return "io"
}
func project(store *activitystore.Store, sourceID, harness string, records []ai.LocalActivityRecord, b *activitystore.Batch) error {
	sessions := map[string]*activitystore.Session{}
	turns := map[string]*activitystore.Turn{}
	obs := map[string]bool{}
	usage := map[string]int{}
	// Codex user messages and counters normally omit turn_id. Use the same
	// source-order lifecycle reducer as direct-user matching. Never guess a
	// boundary from a timestamp, continuation suffix or aborted segment.
	var segments []activitysegment.Event
	if harness == "codex" {
		for _, r := range records {
			segments = append(segments, activitysegment.Event{SourceID: sourceID, SessionID: r.SessionID, Kind: r.Kind, Role: r.Role, TurnID: r.TurnID})
		}
		segments = activitysegment.Codex(segments)
	}
	for i, r := range records {
		if harness == "codex" && r.TurnID == "" && segments[i].Status == "complete" && (r.Role == "user" || r.Kind == "token_count") {
			if r.Usage == nil || r.OwnerID == "" || r.OwnerID == r.SessionID {
				r.TurnID = segments[i].TurnID
			}
		}
		if r.Offset < 0 || r.Timestamp.IsZero() {
			continue
		}
		nativeSession := r.SessionID
		if nativeSession == "" {
			nativeSession = sourceID
		}
		sid := store.ScopedID("session", harness, nativeSession)
		if sessions[sid] == nil {
			sessions[sid] = &activitystore.Session{ID: sid, Status: "unknown"}
		}
		var tid string
		if r.TurnID != "" {
			tid = store.ScopedID("turn", harness, nativeSession, r.TurnID)
			if turns[tid] == nil {
				turns[tid] = &activitystore.Turn{ID: tid, SessionID: sid, Status: "unknown"}
			}
		}
		timestamp := r.Timestamp.UnixMilli()
		offset := strconv.FormatInt(r.Offset, 10)
		kind, role := "", ""
		switch r.Kind {
		case "message":
			if r.Role == "user" || r.Role == "assistant" || r.Role == "tool" {
				kind, role = "message", r.Role
			}
		case "task_started":
			kind = "turn_start"
			if tid != "" {
				turn := turns[tid]
				if turn.StartedMS != nil && *turn.StartedMS != timestamp {
					turn.Status = "conflicting"
				} else {
					turn.StartedMS = &timestamp
				}
				if turn.Status == "unknown" {
					turn.Status = "active"
				}
			}
		case "task_complete", "turn_aborted":
			kind = "turn_completed"
			if r.Kind == "turn_aborted" {
				kind = "turn_aborted"
			}
			if tid != "" {
				turn := turns[tid]
				terminal := "completed"
				if r.Kind == "turn_aborted" {
					terminal = "aborted"
				}
				if turn.EndedMS != nil && (*turn.EndedMS != timestamp || turn.Status != terminal) {
					turn.Status = "conflicting"
				} else if turn.Status != "conflicting" {
					turn.Status = terminal
				}
				turn.EndedMS = &timestamp
			}
		case "lineage":
			if harness == "claude" && r.NodeID != "" && tid != "" {
				kind = "lineage"
			}
		case "usage", "token_count":
			kind = "usage"
		case "compacted":
			// Native replacement history is not new user activity. Preserve its
			// distinct record and cumulative owner usage without replaying echoes.
			kind = "compacted"
		}
		if kind == "" {
			continue
		}
		id := store.ScopedID("observation", sourceID, offset, kind, role)
		if !obs[id] {
			obs[id] = true
			var node string
			if harness == "claude" && r.NodeID != "" && tid != "" {
				node = store.ScopedID("turn", harness, nativeSession, r.NodeID)
			}
			b.Observations = append(b.Observations, activitystore.Observation{NodeID: node, CompletedMS: r.CompletedMS, ID: id, SessionID: sid, TurnID: tid, Kind: kind, Role: role, TimestampMS: timestamp})
		}
		if r.Usage == nil {
			continue
		}
		u := r.Usage
		if u.Semantics != "delta" && u.Semantics != "cumulative" {
			return errors.New("invalid activity usage semantics")
		}
		scopeKind, scopeNative, usageID := "session", nativeSession, store.ScopedID("usage", sourceID, offset, kind, role)
		if harness == "codex" {
			scopeKind = "owner"
			scopeNative = r.OwnerID
			if scopeNative == "" {
				scopeNative = nativeSession
			}
		}
		if harness == "claude" && r.NativeKey != "" {
			scopeKind = "message"
			scopeNative = nativeSession + "\x00" + r.NativeKey
			usageID = store.ScopedID("usage-message", sourceID, nativeSession, r.NativeKey)
		}
		event := activitystore.UsageEvent{Model: r.Model, ID: usageID, SessionID: sid, TurnID: tid, TimestampMS: timestamp, Semantics: u.Semantics, ScopeID: store.ScopedID("usage-scope", harness, scopeKind, scopeNative), ScopeKind: scopeKind, Ordinal: r.Offset, InputTokens: u.Input, CachedTokens: u.CachedInput, CacheWriteTokens: u.CacheWrite, OutputTokens: u.Output, ReasoningTokens: u.Reasoning}
		if index, exists := usage[usageID]; exists {
			// Streaming message snapshots replace earlier snapshots of this
			// identity. Equal-valued distinct offsets are not suppressed.
			b.Usage[index] = event
		} else {
			usage[usageID] = len(b.Usage)
			b.Usage = append(b.Usage, event)
		}
	}
	for _, v := range sessions {
		b.Sessions = append(b.Sessions, *v)
	}
	for _, v := range turns {
		if v.StartedMS != nil && v.EndedMS != nil && *v.StartedMS > *v.EndedMS {
			v.Status = "conflicting"
		}
		b.Turns = append(b.Turns, *v)
	}
	return nil
}
