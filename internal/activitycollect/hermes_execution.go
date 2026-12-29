//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"context"
	"io"
	"sort"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/agentrecord"
	"github.com/Clockoli/cli/pkg/ai"
)

func CollectLinkedHermes(ctx context.Context, store *activitystore.Store, path string, start, end time.Time) error {
	return CollectLinkedHermesWithHistory(ctx, store, path, start, end, nil)
}

// CollectLinkedHermesWithHistory accepts an authorized local TUI stream.
// Its contents are consumed by the provenance verifier and never persisted.
func CollectLinkedHermesWithHistory(ctx context.Context, store *activitystore.Store, path string, start, end time.Time, history io.Reader) error {
	return collectLinkedHermes(ctx, store, path, start, end, history, false)
}

// RefreshLinkedHermesUsage retries verified bills without replacing measured
// intervals or expiring saved worker evidence on a collection-only wake.
func RefreshLinkedHermesUsage(ctx context.Context, store *activitystore.Store, path string, start, end time.Time, history io.Reader) error {
	return collectLinkedHermes(ctx, store, path, start, end, history, true)
}

func collectLinkedHermes(ctx context.Context, store *activitystore.Store, path string, start, end time.Time, history io.Reader, usageOnly bool) error {
	id, e := store.SourceID("hermes", "sqlite", path)
	if e != nil {
		return e
	}
	cursor, found, e := store.Cursor(ctx, id)
	// An undiscovered source cannot have linked work. A known source still
	// needs a complete authenticated cursor for the requested window.
	if e != nil || !found {
		return e
	}
	if cursor.Status != "complete" || cursor.SourceIdentity != SQLiteWindowIdentity(store, "hermes", id, start, end) {
		return activitystore.ErrConflict
	}
	requests, e := store.LinkedRequests(ctx, id, cursor.Generation, start.UnixMilli(), end.UnixMilli())
	if e != nil || len(requests) == 0 {
		return e
	}
	models := map[string]string{}
	ops, parents, sessions, e := ai.ReadHermesResourcesWithHistory(ctx, path, start, end, history, func(row ai.LocalHermesDateMessage) string {
		ev := store.ScopedID("observation", id, row.SessionID, "id:"+strconv.FormatInt(row.ID, 10))
		if row.MessageUID != "" {
			ev = store.ScopedID("observation", id, "uid:"+row.MessageUID, "user", strconv.FormatInt(row.Timestamp.UnixMilli(), 10))
		}
		if requests[ev] != store.ScopedID("session", "hermes", id, row.SessionID) {
			return ""
		}
		return ev
	}, models)
	if e != nil {
		return e
	}
	var proofs []activitystore.HermesSessionProof
	for _, v := range sessions {
		proofs = append(proofs, activitystore.HermesSessionProof{
			CompressionOnly: v.CompressionOnly, Session: store.ScopedID("session", "hermes", id, v.SessionID), ClosedMS: v.ClosedMS, SnapshotMS: v.SnapshotMS,
			Evidence: v.Evidence, Proof: hermesProof(v.Usage), AnchorTotal: v.AnchorTotal, AnchorOutput: v.AnchorOutput})
	}
	if usageOnly {
		if e = store.RefreshHermesSessionUsage(ctx, id, cursor, requests, proofs...); e != nil {
			return e
		}
		return refreshHermesWorkerReasoning(ctx, store, path, id, cursor)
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
		work = append(work, activitystore.NativeExecution{Derived: op.Derived, Proof: hermesProof(op.Usage), Evidence: op.Evidence, Operation: store.ScopedID("hermes-worker", id, op.Delegation, strconv.Itoa(op.Index)), Child: store.ScopedID("session", "hermes", id, op.Child), Usage: store.ScopedID("hermes-session-usage", id, op.Child), CompletedMS: op.CompletedMS, DurationMS: op.DurationMS})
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
		if parent.PrimaryModel != "" {
			models[parent.Evidence] = parent.PrimaryModel
		}
		basis := "derived-parent"
		if parent.Partial {
			basis = "derived-prefix"
		}
		busy := append(append([][2]int64(nil), workers[parent.Evidence]...), parent.Delegated...)
		for _, ev := range parent.Related {
			if ev != parent.Evidence {
				busy = append(append([][2]int64(nil), busy...), workers[ev]...)
			}
		}
		parts := parentOnly(parent.Start, parent.End, busy)
		for i, span := range parts {
			var proof *activitystore.HermesProof
			if i == len(parts)-1 && span[1] == parent.End && !parent.Partial {
				proof = hermesProof(parent.Usage)
			}
			spans = append(spans, activitystore.InstructionSpan{Proof: proof, Evidence: parent.Evidence, Start: span[0], End: span[1], Basis: basis, Model: parent.Model})
		}
	}

	if e = store.SaveHermesResources(ctx, id, cursor, spans, requests, models, proofs...); e != nil {
		return e
	}
	return refreshHermesWorkerReasoning(ctx, store, path, id, cursor)
}

// This pass changes metadata only, including previously measured workers
// whose temporary execution logs have since expired.
func refreshHermesWorkerReasoning(ctx context.Context, store *activitystore.Store, path, id string, cursor activitystore.CursorState) error {
	targets, err := store.HermesReasoningTargets(ctx, id, cursor)
	if err != nil || len(targets) == 0 {
		return err
	}
	children := make(map[string]activitystore.NativeExecution, len(targets))
	lo, hi := targets[0].CompletedMS, targets[0].CompletedMS
	for _, target := range targets {
		children[target.Child] = target
		lo, hi = min(lo, target.CompletedMS), max(hi, target.CompletedMS)
	}
	var proof []activitystore.NativeReasoning
	err = ai.ReadHermesWorkerReasoning(ctx, path, time.UnixMilli(lo), time.UnixMilli(hi+1), func(session, model, effort string, closed int64) {
		target, ok := children[store.ScopedID("session", "hermes", id, session)]
		if !ok || target.CompletedMS != closed {
			return
		}
		proof = addReasoning(proof, "operation", target.Operation, model, effort, agentrecord.WorkerLaunch)
		proof = addReasoning(proof, "usage", target.Usage, model, effort, agentrecord.WorkerLaunch)
	})
	if err != nil {
		return err
	}
	return store.SaveNativeReasoning(ctx, id, cursor, proof)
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
	return &activitystore.HermesProof{Model: v.Model, Counters: v.Counters, ByModel: v.ByModel}
}
