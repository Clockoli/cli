package clockoli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type strategyAdmission func([]d.Event, []d.Record) ([]d.Event, error)

// strategyAutomaticPass consumes the ordinary collector and bridge snapshot.
// It creates no alternate activity database and never scans a source absent
// from complete collector cursors. The scheduler retains the outer sync lock.
func strategyAutomaticPass(ctx context.Context, transport clockolitime.TransportSnapshot, root string, collected collectionReport, selected map[string]bool, asOf time.Time, depth int, reviewDelay time.Duration, runner ap.StructuredRunner, admit strategyAdmission) (strategyIncrementalSummary, int, error) {
	var summary strategyIncrementalSummary
	if transport.Snapshot.Completeness != clockolitime.Complete || len(transport.Actors) != 1 || transport.Repository.ID <= 0 || transport.Repository.Branch == "" || transport.Repository.StorageLogin == "" {
		return summary, 0, errors.New("unverified Strategy D time scope")
	}
	actor := transport.Actors[0]
	if actor.Name != transport.Repository.StorageLogin || actor.Kind == "" || actor.ID == "" {
		return summary, 0, errors.New("ambiguous Strategy D actor")
	}
	for _, r := range transport.Snapshot.Records {
		if r.ActorKind != actor.Kind || r.ActorID != actor.ID || r.StartUTC.IsZero() || r.EndUTC.Before(r.StartUTC) {
			return summary, 0, errors.New("invalid Strategy D time record")
		}
	}
	if runner != nil && admit == nil {
		return summary, 0, errors.New("automatic semantic privacy admission unavailable")
	}
	store, err := activitystore.OpenExistingWritable(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		return summary, 0, err
	}
	defer store.Close()
	p := AttributionRunPreparation{Destination: "github:" + strconv.FormatInt(transport.Repository.ID, 10) + ":" + transport.Repository.Branch,
		StorageLogin: transport.Repository.StorageLogin, ActorKind: actor.Kind, ActorID: actor.ID, AttestUnfiltered: true}
	scopeID := store.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
	if err := store.ImportClockoliSnapshot(ctx, activitystore.TimeImportScope{Destination: p.Destination, StorageLogin: p.StorageLogin, ActorKind: p.ActorKind, ActorID: p.ActorID, CompleteIndexValidated: true}, transport.Snapshot); err != nil {
		return summary, 0, err
	}
	graph, err := clockolitime.VerifiedRelationshipGraph(transport)
	if err != nil {
		return summary, 0, err
	}
	digest := sha256.Sum256(graph)
	p.Graph, err = automaticPrivateInput(root, "graph-"+hex.EncodeToString(digest[:])+".json", graph)
	if err != nil {
		return summary, 0, err
	}
	if err := runPreparationTasks(ctx, store, p, transport.Snapshot); err != nil {
		return summary, 0, err
	}
	records, tasks, err := strategyIncrementalCatalog(store, scopeID, transport.Snapshot)
	if err != nil {
		return summary, 0, err
	}
	start := asOf.UTC().Add(-7 * 24 * time.Hour)
	events, deferred, err := strategyAutomaticNative(ctx, store, root, collected, selected, start, asOf.UTC())
	if err != nil {
		return summary, deferred, err
	}
	if admit != nil {
		events, err = admit(events, records)
		if err != nil {
			return summary, deferred, err
		}
	}
	model, err := automaticCodexModel()
	if err != nil {
		return summary, deferred, err
	}
	summary, err = strategyExecuteIncremental(ctx, store, scopeID, model, root, runner, events, records, tasks, start, asOf.UTC(), depth, reviewDelay)
	return summary, deferred, err
}
