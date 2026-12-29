package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	store "github.com/Clockoli/cli/internal/activitystore"
	corpus "github.com/Clockoli/cli/internal/attributioncorpus"
	native "github.com/Clockoli/cli/internal/attributionnative"
	parity "github.com/Clockoli/cli/internal/attributionparity"
	source "github.com/Clockoli/cli/internal/attributionsource"
	ct "github.com/Clockoli/cli/internal/clockolitime"
)

// Detailed traces are only held inside this process. Diagnostics never return
// evidence, project names, source identifiers, tasks or local paths.
type genericReview struct {
	prepareOnly                                         bool
	window                                              activityWindow
	segmentation, indexing, preparation, projection     time.Duration
	Eligible, Pending, Linked, Reused, CalendarRequests int
	ExecutionMS, Tokens                                 *int64
	adjacent                                            bool
	trace, draft                                        []byte
	evidence                                            map[string]PortActivityEvidence
	links                                               map[string]string
	calendar                                            taskCalendar
}

func (g *genericReview) run(ctx context.Context, s *store.Store, snapshot ct.TransportSnapshot, items []activitycollect.GenericRequest, now time.Time, root string) error {
	now = now.UTC().Truncate(time.Millisecond)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -6)
	if g.prepareOnly {
		start, now = g.window.Start, g.window.End
	}
	flags, e := automaticSyncScopeForWindow(snapshot, activityWindow{start, now})
	if e != nil {
		return e
	}
	p := flags.prepare
	p.Graph = filepath.Join(root, "graph")
	graph, e := ct.VerifiedRelationshipGraph(snapshot)
	if e != nil {
		return e
	}
	if e = os.WriteFile(p.Graph, graph, 0600); e != nil {
		return e
	}
	scope := s.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
	if e = s.ImportClockoliSnapshot(ctx, store.TimeImportScope{Destination: p.Destination, StorageLogin: p.StorageLogin, ActorKind: p.ActorKind, ActorID: p.ActorID, CompleteIndexValidated: true}, snapshot.Snapshot); e != nil {
		return e
	}
	if e = runPreparationTasks(ctx, s, p, snapshot.Snapshot); e != nil {
		return e
	}
	return g.reviewScope(ctx, s, snapshot, items, start, now, root, p, scope)
}

// The caller has already validated and imported the complete catalog. Never
// re-import a subset while replaying a previously sealed scope.
func (g *genericReview) reviewScope(ctx context.Context, s *store.Store, snapshot ct.TransportSnapshot, items []activitycollect.GenericRequest, start, now time.Time, root string, p AttributionRunPreparation, scope string) error {
	begin := time.Now()
	rev, _, e := s.TimeScopeRevision(ctx, scope)
	if e != nil {
		return e
	}
	input := PortDecisionTranslation{ScopeID: scope, ScopeRevision: rev, Tasks: map[string]PortTaskEvidence{}, Evidence: map[string]PortActivityEvidence{}, ModelID: "offline", PromptVersion: "v4", AlgorithmVersion: "generic-port-v4", deterministicOnly: true}
	repos := map[string]bool{}
	for _, r := range snapshot.Snapshot.CatalogRecords() {
		id := s.ScopedID("clockoli-time-task", scope, r.TaskKind, r.TaskID)
		version, ok, e := s.AttributionTaskRevision(ctx, id)
		if e != nil || !ok {
			return store.ErrConflict
		}
		input.Tasks[runPreparationTaskAlias(r.URL)] = PortTaskEvidence{URL: r.URL, TaskID: id, Revision: version}
		u, e := url.Parse(r.URL)
		if e != nil {
			return e
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if u.Host == "github.com" && len(parts) >= 4 {
			repos[strings.ToLower(parts[0]+"/"+parts[1])] = true
		}
	}
	path := func(n string) string { return filepath.Join(root, n) }
	key := []byte(s.ScopedID("generic-alias-v1", scope))
	idKey := []byte(s.ScopedID("generic-identity-v1", scope))
	for name, b := range map[string][]byte{"identity": idKey, "alias": key, "inventory": []byte("{}")} {
		if e = os.WriteFile(path(name), b, 0600); e != nil {
			return e
		}
	}
	src := source.Config{IdentityKey: path("identity"), SourceMap: path("inventory"), Output: path("index"), TitlesOutput: path("titles"), CohortStartUTC: p.CohortStartUTC, CutoffUTC: p.CutoffUTC}
	docs := corpus.Config{IdentityKey: src.IdentityKey, AliasKey: path("alias"), Inventory: src.SourceMap, SourceIndex: src.Output, Output: path("segments"), CohortStartUTC: p.CohortStartUTC, CutoffUTC: p.CutoffUTC, Generic: map[string]source.GenericSegment{}}
	act := native.Config{IdentityKey: src.IdentityKey, AliasKey: docs.AliasKey, Inventory: src.SourceMap, SourceIndex: src.Output, Corpus: docs.Output, Output: path("activities"), CohortStartUTC: p.CohortStartUTC, CutoffUTC: p.CutoffUTC, Generic: map[string]source.GenericSegment{}}
	// One undated shell history entry cannot corroborate two Kimi
	// occurrences, even in separate sessions. A UI resume response
	// is event-bound. Suppress exact UI replays across forks as well.
	unique := genericUniqueWitnesses(s, items)
	for _, r := range items {
		if !repos[r.Repository] || r.Start.Before(start) || !r.Start.Before(now) || r.End.After(now) || !parity.SafeLocalInput(r.Body) || !unique(r) {
			continue
		}
		o, ok, e := s.ReconciliationObservationByID(ctx, r.ID)
		if e != nil || !ok || o.SourceCursor != r.Cursor || o.SourceID != r.Source || o.TimestampMS != r.Start.UnixMilli() || s.VerifyGenericRequest(ctx, r.ID, r.Source, r.Session, r.Turn, r.Body) != nil {
			return store.ErrConflict
		}
		seg := source.GenericSegment{ID: r.ID, Source: r.Session, Agent: r.Agent, Repository: r.Repository, Text: r.Body, Turn: r.Turn, Fingerprint: r.Cursor.Fingerprint, Start: r.Start, End: r.End}
		event := corpus.IdentityEvent(idKey, r.Agent, r.Session, r.ID)
		alias := corpus.DigestAlias(key, "E", event)
		src.Generic = append(src.Generic, seg)
		docs.Generic[event] = seg
		act.Generic[alias] = seg
		input.Evidence[native.ActivityAlias(key, alias)] = PortActivityEvidence{ID: r.ID, SourceID: r.Source, Cursor: r.Cursor}
	}
	g.Eligible = len(src.Generic)
	g.evidence = input.Evidence
	g.links = map[string]string{}
	// An empty or probable-only cohort is an ordinary successful review.
	// Still reconcile earlier publications, even if every row is now blocked.
	var decisions []store.ReconciliationDecision
	if g.Eligible != 0 {
		if _, e = source.Build(ctx, src); e != nil {
			return e
		}
		if _, e = corpus.Build(ctx, docs); e != nil {
			return e
		}
		g.segmentation = time.Since(begin)
		begin = time.Now()
		if _, e = native.Build(ctx, act); e != nil {
			return e
		}
		g.indexing = time.Since(begin)
		begin = time.Now()
		manifest, e := runPreparationManifest(snapshot.Snapshot)
		if e != nil {
			return e
		}
		if e = os.WriteFile(path("manifest"), []byte(manifest), 0600); e != nil {
			return e
		}
		in := parity.Inputs{ActivityDB: act.Output, Manifest: path("manifest"), Graph: path("graph"), CohortStartUTC: p.CohortStartUTC, CutoffUTC: p.CutoffUTC, Policy: parity.GeneralLexicalPolicy}
		var history []parity.ContinuationContext
		if g.adjacent {
			aliases := map[string]string{}
			for a, o := range input.Evidence {
				aliases[o.ID] = a
			}
			prev := map[string]string{}
			for _, r := range items {
				if a, b := aliases[r.ID], aliases[r.Previous]; a != "" && b != "" {
					prev[a] = b
				}
			}
			history = []parity.ContinuationContext{{GenericPrevious: prev}}
		}
		if e = parity.Run(in, path("offline"), history...); e != nil {
			return e
		}
		g.draft, e = os.ReadFile(path("offline/provider-input-draft-v4.json"))
		if e != nil {
			return e
		}
		g.trace, e = os.ReadFile(path("offline/preflight-trace-v4.json"))
		if e != nil {
			return e
		}
		input.Draft, input.Trace = g.draft, g.trace
		var submitted struct {
			Cases []json.RawMessage `json:"cases"`
		}
		if json.Unmarshal(g.draft, &submitted) != nil {
			return errors.New("invalid offline draft")
		}
		g.Pending = len(submitted.Cases)
		if g.prepareOnly {
			return nil
		}
		input.BatchContextID = s.ScopedID("generic-offline", scope, string(g.draft), string(g.trace))
		decisions, e = TranslatePortDecisions(s, input)
		if e != nil {
			return e
		}
	}
	if g.prepareOnly {
		return nil
	}
	sets := map[string]*store.ReconciliationCandidateSet{}
	for _, d := range decisions {
		if d.Category != "explicit" || d.Outcome != "linked" {
			return store.ErrConflict
		}
		if sets[d.EvidenceID] == nil {
			sets[d.EvidenceID] = &store.ReconciliationCandidateSet{ScopeID: scope, EvidenceID: d.EvidenceID, AlgorithmVersion: d.AlgorithmVersion, ModelID: d.ModelID, PromptVersion: d.PromptVersion, CandidateSetID: d.CandidateSetID, ContextID: d.ContextID, SourceID: d.SourceID, SourceCursor: d.SourceCursor, ScopeRevision: rev}
		}
		k := sets[d.EvidenceID]
		k.Decisions = append(k.Decisions, d)
		g.links[d.EvidenceID] = d.TaskID
	}
	// Eligibility can disappear without a source edit (a newly discovered
	// fork, for example). Supersede only this offline namespace, inside the
	// reviewed window. Never withdraw older or specialized publications.
	var publish []store.ReconciliationCandidateSet
	seen := map[string]bool{}
	for _, r := range items {
		if seen[r.Source] {
			continue
		}
		seen[r.Source] = true
		old, err := s.ListCurrentReconciliationPublications(ctx, r.Source, scope, input.AlgorithmVersion, input.ModelID, input.PromptVersion)
		if err != nil {
			return err
		}
		for _, prior := range old {
			if sets[prior.EvidenceID] != nil {
				continue
			}
			o, ok, err := s.ReconciliationObservationByID(ctx, prior.EvidenceID)
			if err != nil || !ok || o.SourceCursor != r.Cursor || o.SourceID != r.Source {
				return store.ErrConflict
			}
			if o.TimestampMS < start.UnixMilli() || o.TimestampMS >= now.UnixMilli() {
				continue
			}
			empty := s.ScopedID("generic-empty", scope, prior.EvidenceID)
			publish = append(publish, store.ReconciliationCandidateSet{ScopeID: scope, ScopeRevision: rev, SourceID: r.Source, SourceCursor: r.Cursor, EvidenceID: prior.EvidenceID, AlgorithmVersion: input.AlgorithmVersion, ModelID: input.ModelID, PromptVersion: input.PromptVersion, ExpectedVersion: prior.Version, ContextID: empty, CandidateSetID: empty})
		}
	}
	for _, k := range sets {
		k.ExpectedVersion, e = s.ReconciliationCandidateSetVersion(ctx, *k)
		if e != nil {
			return e
		}
		reusable := len(k.Decisions) > 0
		for _, d := range k.Decisions {
			prior, ok, e := s.ReconciliationDecision(ctx, d)
			if e != nil {
				return e
			}
			if !ok || prior.ID != d.ID || prior.Outcome != d.Outcome {
				reusable = false
			}
		}
		if reusable {
			g.Reused++
			continue
		}
		publish = append(publish, *k)
	}
	if e = s.PublishReconciliationCandidateSets(ctx, publish); e != nil {
		return e
	}
	g.Linked = len(sets)
	g.preparation = time.Since(begin)
	begin = time.Now()
	g.calendar, e = projectScope(s, snapshot, scope, start, now)
	if e != nil {
		return e
	}
	// Use only the authenticated scope. Each operation appears once even
	// when shared by multiple tasks. Unknown measurements remain nil.
	requests := map[int]bool{}
	add := func(dst **int64, v *int64) {
		if v == nil {
			return
		}
		if *dst == nil {
			*dst = new(int64)
		}
		**dst += *v
	}
	for _, w := range g.calendar.Work {
		requests[w.Request] = true
		add(&g.ExecutionMS, w.Duration)
		add(&g.Tokens, w.Tokens)
	}
	g.CalendarRequests = len(requests)
	g.projection = time.Since(begin)
	return nil
}

func genericUniqueWitnesses(s *store.Store, items []activitycollect.GenericRequest) func(activitycollect.GenericRequest) bool {
	copyKey := func(r activitycollect.GenericRequest) string {
		stamp := r.Start.String()
		if r.Agent == "kimi" {
			stamp = ""
		}
		return s.ScopedID("generic-copy", r.Agent, r.Repository, r.Body, stamp)
	}
	copies := map[string]int{}
	for _, r := range items {
		copies[copyKey(r)]++
	}
	return func(r activitycollect.GenericRequest) bool { return copies[copyKey(r)] == 1 }
}
