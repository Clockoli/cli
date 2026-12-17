//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"context"
	"sort"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func CollectLinkedHermes(ctx context.Context, store *activitystore.Store, path string, start, end time.Time) error {
	id, e := store.SourceID("hermes", "sqlite", path)
	if e != nil {
		return e
	}
	cursor, found, e := store.Cursor(ctx, id)
	if e != nil || !found || cursor.Status != "complete" || cursor.SourceIdentity != SQLiteWindowIdentity(store, "hermes", id, start, end) {
		return activitystore.ErrConflict
	}
	requests, e := store.LinkedRequests(ctx, id, cursor.Generation, start.UnixMilli(), end.UnixMilli())
	if e != nil || len(requests) == 0 {
		return e
	}
	ops, parents, sessions, e := ai.ReadHermesResources(ctx, path, start, end, func(row ai.LocalHermesDateMessage) string {
		ev := store.ScopedID("observation", id, row.SessionID, "id:"+strconv.FormatInt(row.ID, 10))
		if row.MessageUID != "" {
			ev = store.ScopedID("observation", id, "uid:"+row.MessageUID, "user", strconv.FormatInt(row.Timestamp.UnixMilli(), 10))
		}
		if requests[ev] != store.ScopedID("session", "hermes", id, row.SessionID) {
			return ""
		}
		return ev
	})
	if e != nil {
		return e
	}
	work := make([]activitystore.NativeExecution, 0, len(ops))
	independent := map[string]bool{}
	for _, sid := range requests {
		independent[sid] = true
	}
	for _, op := range ops {
		// An independently attributed child owns its own time and usage.
		if independent[store.ScopedID("session", "hermes", id, op.Child)] {
			continue
		}
		work = append(work, activitystore.NativeExecution{Derived:op.Derived,Proof: hermesProof(op.Usage), Evidence: op.Evidence, Operation: store.ScopedID("hermes-worker", id, op.Delegation, strconv.Itoa(op.Index)), Child: store.ScopedID("session", "hermes", id, op.Child), Usage: store.ScopedID("hermes-session-usage", id, op.Child), CompletedMS: op.CompletedMS, DurationMS: op.DurationMS})
	}
	if e = store.SaveExecutions(ctx, id, cursor.Generation, requests, work); e != nil {
		return e
	}
	// Use the reconciled rows, including saved durations whose ephemeral
	// runner logs have since expired.
	workers, e := store.WorkerIntervals(ctx, id, cursor.Generation)
	if e != nil {
		return e
	}
	var spans []activitystore.InstructionSpan
	for _, parent := range parents {
		basis := "derived-parent"
		if parent.Partial {
			basis = "derived-prefix"
		}
		parts := parentOnly(parent.Start, parent.End, workers[parent.Evidence])
		for i, span := range parts {
			var proof *activitystore.HermesProof
			if i == len(parts)-1 && span[1] == parent.End && !parent.Partial {
				proof = hermesProof(parent.Usage)
			}
			spans = append(spans, activitystore.InstructionSpan{Proof: proof, Evidence: parent.Evidence, Start: span[0], End: span[1], Basis: basis})
		}
	}
	var proofs []activitystore.HermesSessionProof
	for _, v := range sessions {
		proofs = append(proofs, activitystore.HermesSessionProof{
			CompressionOnly: v.CompressionOnly, Session: store.ScopedID("session", "hermes", id, v.SessionID), ClosedMS: v.ClosedMS,SnapshotMS:v.SnapshotMS,
			Evidence: v.Evidence, Proof: hermesProof(v.Usage)})
	}
	return store.SaveWindowSpans(ctx, id, cursor, spans, requests, proofs...)
}

// Worker durations remain cumulative across distinct parallel agents.
// Only the part of the parent not covered by any worker adds effort.
func parentOnly(lo, hi int64, workers [][2]int64) [][2]int64 {
	sort.Slice(workers, func(i, j int) bool { return workers[i][0] < workers[j][0] })
	var result [][2]int64
	for _, w := range workers {
		if w[0] >= hi {
			break
		}
		if lo < w[0] {
			result = append(result, [2]int64{lo, w[0]})
		}
		lo = max(lo, w[1])
	}
	if lo < hi {
		result = append(result, [2]int64{lo, hi})
	}
	return result
}

func hermesProof(v *ai.HermesOwnedUsage) *activitystore.HermesProof {
	if v == nil {
		return nil
	}
	return &activitystore.HermesProof{Model: v.Model, Counters: v.Counters}
}
