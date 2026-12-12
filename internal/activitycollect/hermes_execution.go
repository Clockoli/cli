//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitycollect

import (
	"context"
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
	ops, e := ai.ReadHermesExecutions(ctx, path, start, end, func(row ai.LocalHermesDateMessage) string {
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
	for _, op := range ops {
		work = append(work, activitystore.NativeExecution{Evidence: op.Evidence, Operation: store.ScopedID("hermes-worker", id, op.Delegation, strconv.Itoa(op.Index)), Child: store.ScopedID("session", "hermes", id, op.Child), Usage: store.ScopedID("hermes-session-usage", id, op.Child), CompletedMS: op.CompletedMS, DurationMS: op.DurationMS})
	}
	return store.SaveExecutions(ctx, id, cursor.Generation, requests, work)
}
