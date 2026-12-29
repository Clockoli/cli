package activitycollect

import (
	"context"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// CollectHermesDateRange stages 200 records at a time. Reopening a WAL read
// transaction revalidates the staged prefix before reusing it. A change to
// that prefix restarts the window without touching published evidence.
func CollectHermesDateRange(ctx context.Context, store *activitystore.Store, source ai.LocalActivitySource, start, end time.Time) (Outcome, error) {
	if store == nil || source.Harness != "hermes" || source.Type != "sqlite" || source.Path == "" || start.IsZero() || !start.Before(end) {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid Hermes date source or range")
	}
	id, err := store.SourceID("hermes", "sqlite", source.Path)
	if err != nil {
		return Outcome{Status: "unavailable", ErrorCode: "invalid_data"}, errors.New("invalid Hermes date source")
	}

	return collectVerifiedWindow(ctx, store, source, id, start, end, func() (Outcome, error) {
		out, err := collectSQLiteWindow(ctx, store, source, id, start, end, func(fingerprint hash.Hash, emit func(activitystore.Batch, int) error) error {
			return ai.StreamHermesWindow(ctx, source.Path, start, end, false, func(rows []ai.LocalHermesDateMessage, owners []ai.LocalHermesSessionRow) error {

				batch := activitystore.Batch{}
				seen := make(map[string]bool, len(rows))
				for _, row := range rows {
					if row.ID <= 0 || row.SessionID == "" || row.Timestamp.IsZero() || row.Timestamp.UnixMilli() < start.UnixMilli() || row.Timestamp.UnixMilli() >= end.UnixMilli() {
						return errHermesInvalidMetadata
					}
					role := ""
					switch row.Role {
					case "user", "assistant", "tool":
						role = row.Role
					}
					sid := store.ScopedID("session", "hermes", id, row.SessionID)
					native := "id:" + strconv.FormatInt(row.ID, 10)
					if row.MessageUID != "" {
						native = "uid:" + row.MessageUID
					}
					var oid string
					if row.MessageUID != "" {
						oid = store.ScopedID("observation", id, native, role, strconv.FormatInt(row.Timestamp.UnixMilli(), 10))
					} else {
						oid = store.ScopedID("observation", id, row.SessionID, native)
					}
					var proof string
					if role == "user" && row.ContentDigest != "" {
						proof = store.ScopedID("hermes-direct-v1", oid, row.ContentDigest, fmt.Sprint(row.DisplayKind, row.CompressedSummary))
					}
					if !seen[oid] {
						batch.Observations = append(batch.Observations, activitystore.Observation{ID: oid, RequestDigest: proof, SessionID: sid, Kind: "message", Role: role, TimestampMS: row.Timestamp.UnixMilli()})
						seen[oid] = true
					}
					fmt.Fprintf(fingerprint, "m:%d:%s:%s:%s:%d:%s;", row.ID, oid, sid, role, row.Timestamp.UnixMilli(), store.ScopedID("hermes-request", row.ContentDigest, fmt.Sprint(row.DisplayKind, row.CompressedSummary)))
				}
				for _, row := range owners {
					startMS, e := hermesMillis(row.StartedAt)
					if e != nil {
						return e
					}
					endMS, e := hermesMillis(row.EndedAt)
					if e != nil {
						return e
					}
					lastMS, e := hermesMillis(row.LastActivityAt)
					if e != nil {
						return e
					}
					sid := store.ScopedID("session", "hermes", id, row.ID)
					status := "unknown"
					if startMS != nil {
						status = "active"
					}
					if endMS != nil {
						status = "completed"
					}
					if startMS != nil && endMS != nil && *startMS > *endMS {
						status = "conflicting"
					}
					batch.Sessions = append(batch.Sessions, activitystore.Session{ID: sid, StartedMS: startMS, EndedMS: endMS, Status: status})
					if startMS != nil {
						batch.Observations = append(batch.Observations, activitystore.Observation{ID: store.ScopedID("session-start", id, row.ID), SessionID: sid, Kind: "session_start", TimestampMS: *startMS})
					}
					if endMS != nil {
						batch.Observations = append(batch.Observations, activitystore.Observation{ID: store.ScopedID("session-end", id, row.ID), SessionID: sid, Kind: "session_end", TimestampMS: *endMS})
					}
					input, e := hermesCounter(row.InputTokens)
					if e != nil {
						return e
					}
					write, e := hermesCounter(row.CacheWriteTokens)
					if e != nil {
						return e
					}
					read, e := hermesCounter(row.CacheReadTokens)
					if e != nil {
						return e
					}
					output, e := hermesCounter(row.OutputTokens)
					if e != nil {
						return e
					}
					reason, e := hermesCounter(row.ReasoningTokens)
					if e != nil {
						return e
					}
					stamp := int64(0)
					for _, v := range []*int64{lastMS, endMS, startMS} {
						if v != nil {
							stamp = *v
							break
						}
					}
					if input != nil || write != nil || read != nil || output != nil || reason != nil {
						batch.Usage = append(batch.Usage, activitystore.UsageEvent{ID: store.ScopedID("hermes-session-usage", id, row.ID), SessionID: sid, Semantics: "cumulative", ScopeKind: "session", ScopeID: store.ScopedID("hermes-session-scope", id, row.ID), TimestampMS: stamp, InputTokens: input, CacheWriteTokens: write, CachedTokens: read, OutputTokens: output, ReasoningTokens: reason})
					}
					origin := store.ScopedID("hermes-context", row.ParentSessionID.String, row.CWD.String, row.GitRepoRoot.String, row.GitBranch.String, row.CreatedSource.String, row.Title.String)
					fmt.Fprintf(fingerprint, "s:%s:%s:%s:%d:%d:%d;", sid, origin, status, nullableMillis(startMS), nullableMillis(endMS), stamp)
					for _, v := range []*int64{input, write, read, output, reason} {
						if v == nil {
							fmt.Fprint(fingerprint, "n;")
						} else {
							fmt.Fprintf(fingerprint, "%d;", *v)
						}
					}
				}

				return emit(batch, len(rows)+len(owners))
			})
		})

		if err == nil && out.Status == "complete" {
			if err = CollectLinkedHermes(ctx, store, source.Path, start, end); err != nil {
				return Outcome{Status: "partial", ErrorCode: "io"}, err
			}
		}
		return out, err
	})
}
