package clockoli

import (
	"context"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	d "github.com/Clockoli/cli/internal/strategyd"
)

func genericCoverageLimited(grant *genericPass) bool {
	if grant == nil {
		return false
	}
	for _, source := range grant.grant.Sources {
		if source.Provider != "kimi" && source.Provider != "kilocode" {
			return true
		}
	}
	return false
}

// Generic human-origin evidence enters the same session classifier after its
// opt-in grant, native source cursor and body proof have all been verified.
// Current generic extraction exposes reconstructable requests for Kimi and
// Kilo Code. Other WakaTime parsers remain collection-only until their native
// instruction provenance has equivalent evidence.
func strategyGenericEvents(ctx context.Context, store *activitystore.Store, grant *genericPass, start, end time.Time) ([]d.Event, int, error) {
	stats, requests, err := activitycollect.CollectGeneric(ctx, store, grant.grant.Sources, true)
	if err != nil {
		return nil, 1, nil
	}
	grant.stats = stats
	if err = grant.verify(ctx); err != nil {
		return nil, 1, nil
	}
	projection := retrospective{store: store, contextLo: start.Add(-72 * time.Hour), start: start, end: end, cleanEvaluatedIDs: true}
	unique := genericUniqueWitnesses(store, requests)
	deferred := 0
	for i, r := range requests {
		if r.Start.IsZero() || r.Start.Before(projection.contextStart()) || !r.Start.Before(end) || !unique(r) {
			deferred++
			continue
		}
		ob, ok, e := store.ReconciliationObservationByID(ctx, r.ID)
		if e != nil || !ok || ob.SourceID != r.Source || ob.SourceCursor != r.Cursor || ob.Role != "user" || ob.TimestampMS != r.Start.UnixMilli() || store.VerifyGenericRequest(ctx, r.ID, r.Source, r.Session, r.Turn, r.Body) != nil {
			deferred++
			continue
		}
		event := d.Event{Agent: r.Agent, Root: r.Session, Session: r.Session, Evidence: r.ID, At: r.Start.UnixMilli(), Ordinal: int64(i), Text: r.Body}
		if e = projection.add(ctx, event, false); e != nil {
			deferred++
			continue
		}
	}
	return projection.events, deferred, nil
}
