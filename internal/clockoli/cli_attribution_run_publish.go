package clockoli

import (
	"context"
	"encoding/json"
	"github.com/Clockoli/cli/internal/privatefs"

	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionmapping"
	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
)

const (
	portPromptVersion              = "python-port-batch-v4"
	portAlgorithmVersion           = "python-port-v4"
	generalLexicalAlgorithmVersion = attributionparity.GeneralLexicalPolicy
)

type attributionRunPublication struct {
	generic        *genericMapping
	live           *attributionsource.HermesInputs
	selection      AttributionRunPreparation
	store          *activitystore.Store
	input          PortDecisionTranslation
	publications   map[string]activitystore.ReconciliationCandidateSet
	query          activitystore.AttributionBatch
	cases          []attributionprovider.BatchCase
	fullCases      []attributionprovider.BatchCase
	reused         map[string]attributionprovider.BatchDecision
	reusedBatch    map[string]activitystore.AttributionBatch
	priorPolicy    map[string]bool
	sourceHashes   map[string]string
	withheld       int
	automatic      bool
	retained       map[string]activitystore.ReconciliationCandidateSet
	providerSource string
	model          string
}

func runPrivateJSON(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info)&0077 != 0 || info.Size() > 8<<20 {
		return nil, errors.New("private attribution artifact unavailable")
	}
	return os.ReadFile(path)
}

// The complete collector cursor is the JSONL digest consumed by the mapper.
// Physical proof belongs to the mapper and publication-boundary callback;
// hashing the whole file here duplicates an unbounded native-source read.
func selectedJSONLCursorDigest(ctx context.Context, store *activitystore.Store, sourceID, path string) (string, error) {
	cursor, found, err := store.Cursor(ctx, sourceID)
	if err != nil || !found || cursor.Generation < 1 || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize || cursor.SourceSize < 0 || !portDigest(cursor.Fingerprint) {
		return "", errors.New("selected JSONL cursor unavailable")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != cursor.SourceSize {
		return "", errors.New("selected JSONL source size changed")
	}
	return cursor.Fingerprint, nil
}

// Resolve every native alias and task URL against the same complete collected
// store before a provider call. Preparation has refreshed the Hermes snapshot
// fingerprint through the existing collector; the mapper additionally checks
// immutable file hashes, exact native identities, and complete cursor CAS.
func prepareAttributionRunPublication(ctx context.Context, c attributionRunFlags, prepared AttributionRunPrepared, snapshot clockolitime.AttributionSnapshot, inventory map[string]attributionsource.Entry, contextToken, fingerprint string, cases []attributionprovider.BatchCase) (*attributionRunPublication, error) {
	store, err := activitystore.OpenExistingWritable(ctx, attributionOptions(c.prepare.DB))
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*attributionRunPublication, error) {
		store.Close()
		return nil, err
	}
	scope := store.ScopedID("clockoli-time-scope", c.prepare.Destination, c.prepare.StorageLogin, c.prepare.ActorKind, c.prepare.ActorID)
	revision, complete, err := store.TimeScopeRevision(ctx, scope)
	if err != nil || !complete {
		return fail(errors.New("complete imported time scope unavailable"))
	}
	tasks := map[string]PortTaskEvidence{}
	for _, record := range snapshot.CatalogRecords() {
		alias := runPreparationTaskAlias(record.URL)
		id := store.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
		taskRevision, found, err := store.AttributionTaskRevision(ctx, id)
		if err != nil || !found || taskRevision < 1 {
			return fail(errors.New("revisioned task unavailable"))
		}
		if previous, ok := tasks[alias]; ok && (previous.TaskID != id || previous.URL != record.URL || previous.Revision != taskRevision) {
			return fail(errors.New("ambiguous task URL identity"))
		}
		tasks[alias] = PortTaskEvidence{URL: record.URL, TaskID: id, Revision: taskRevision}
	}
	var live *attributionsource.HermesInputs
	sourceHashes := map[string]string{}
	sqlitePage := map[string]bool{}
	evidence := map[string]PortActivityEvidence{}
	if c.generic != nil {
		for alias, ev := range c.generic.evidence {
			src, ok := c.generic.sources[ev.SourceID]
			cursor, found, e := store.Cursor(ctx, ev.SourceID)
			if !ok || e != nil || !found || cursor != ev.Cursor || src.Cursor != cursor {
				return fail(activitystore.ErrConflict)
			}
			evidence[alias] = ev
			sourceHashes[ev.SourceID] = cursor.Fingerprint
			sqlitePage[ev.SourceID] = true // bounded cohort, never revoke another date page
		}
	} else {
		identityKey, err := runPrivateJSON(c.prepare.IdentityKey)
		if err != nil || len(identityKey) == 0 || len(identityKey) > 4096 {
			return fail(errors.New("private identity key unavailable"))
		}
		aliasKey, err := runPrivateJSON(c.prepare.AliasKey)
		if err != nil || len(aliasKey) == 0 || len(aliasKey) > 4096 {
			return fail(errors.New("private alias key unavailable"))
		}

		if c.prepare.HermesLive {
			v, e := attributionsource.ReadHermesInputs(ctx, c.prepare.HermesState, c.prepare.CohortStartUTC, c.prepare.CutoffUTC, inventory)
			if e != nil {
				return fail(e)
			}
			live = &v
		}
		sources := make(map[string]attributionmapping.Source, len(inventory))

		for id, entry := range inventory {
			path := entry.SourcePath
			if entry.Agent == "hermes" {
				path = c.prepare.HermesState
			}
			typ := "jsonl"
			if entry.Agent == "hermes" || entry.Agent == "opencode" {
				typ = "sqlite"
			}
			sourceID, err := store.SourceID(entry.Agent, typ, path)
			if err != nil {
				return fail(err)
			}
			digest := ""
			if entry.Agent == "opencode" {
				snapshot, snapshotErr := attributionopencode.ReadWindow(ctx, path, c.prepare.CohortStartUTC, c.prepare.CutoffUTC)
				if snapshotErr != nil || !snapshot.Sessions[entry.NativeSessionID] {
					return fail(errors.New("selected OpenCode source unavailable"))
				}
				digest = snapshot.Fingerprint
				sqlitePage[sourceID] = true
			} else if typ == "jsonl" {
				digest, err = selectedJSONLCursorDigest(ctx, store, sourceID, path)
				if err != nil {
					return fail(errors.New("selected native source unavailable"))
				}
			} else {
				if live != nil {
					digest = live.Digest
				} else {
					digest, err = runPreparationHash(path)
				}
				if err != nil {
					return fail(errors.New("selected native source unavailable"))
				}
			}
			sources[id] = attributionmapping.Source{Agent: entry.Agent, SourcePath: path, NativeSessionID: entry.NativeSessionID, SHA256: digest}
			sourceHashes[sourceID] = digest
		}
		activity := filepath.Join(prepared.Port, "activity.sqlite")
		activityDigest, err := runPreparationHash(activity)
		if err != nil {
			return fail(errors.New("native activity snapshot unavailable"))
		}
		mapped, err := attributionmapping.Build(ctx, attributionmapping.Config{LiveHermes: live, ActivityDB: activity, ActivitySHA256: activityDigest, Sources: sources, IdentityKey: identityKey, AliasKey: aliasKey, Store: store, CohortStartUTC: c.prepare.CohortStartUTC, CutoffUTC: c.prepare.CutoffUTC})
		if err != nil {
			return fail(err)
		}

		for alias, item := range mapped {
			evidence[alias] = PortActivityEvidence{ID: item.EvidenceID, SourceID: item.SourceID, Cursor: item.Cursor}

		}
	}
	aliases := make([]string, 0, len(evidence))
	for alias := range evidence {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	parts := make([]string, 0, len(aliases)+len(tasks)+5)
	parts = append(parts, contextToken, fingerprint, scope, strconv.FormatInt(revision, 10))
	for _, alias := range aliases {
		v := evidence[alias]
		parts = append(parts, alias+":"+v.ID+":"+v.SourceID+":"+strconv.FormatInt(v.Cursor.Generation, 10)+":"+v.Cursor.Fingerprint)
	}
	taskAliases := make([]string, 0, len(tasks))
	for alias := range tasks {
		taskAliases = append(taskAliases, alias)
	}
	sort.Strings(taskAliases)
	for _, alias := range taskAliases {
		v := tasks[alias]
		parts = append(parts, alias+":"+v.TaskID+":"+strconv.FormatInt(v.Revision, 10))
	}
	batchContext := store.ScopedID("python-port-publication-context-v4", parts...)
	model := c.codexModel
	if c.provider == "test" {
		model = "synthetic-test"
	}
	id := store.ScopedID("python-port-batch-invocation-v4", batchContext, model)
	query := activitystore.AttributionBatch{ID: id, ContextID: batchContext, ModelID: model, PromptVersion: portPromptVersion}
	for _, candidate := range cases {
		item := activitystore.AttributionBatchCase{ID: store.ScopedID("python-port-case-v4", candidate.ID)}
		for _, alias := range candidate.TaskOptions {
			task, ok := tasks[alias]
			if !ok {
				return fail(errors.New("unmapped provider task option"))
			}
			item.Offers = append(item.Offers, activitystore.AttributionBatchOffer{TaskID: task.TaskID, TaskRevision: task.Revision})
		}
		query.Cases = append(query.Cases, item)
	}
	draft, err := runPrivateJSON(filepath.Join(prepared.Port, "batch", "provider-input-draft-v4.json"))
	if err != nil {
		return fail(err)
	}
	trace, err := runPrivateJSON(filepath.Join(prepared.Port, "batch", "preflight-trace-v4.json"))
	if err != nil {
		return fail(err)
	}
	algorithm := portAlgorithmVersion
	if c.prepare.MatchingPolicy != "" {
		algorithm = c.prepare.MatchingPolicy
		if algorithm == generalLexicalAlgorithmVersion {
			algorithm = automaticAlgorithm()
		}
	}
	input := PortDecisionTranslation{Draft: draft, Trace: trace, Tasks: tasks, Evidence: evidence, ScopeID: scope, ScopeRevision: revision, ModelID: model, PromptVersion: portPromptVersion, AlgorithmVersion: algorithm, BatchContextID: batchContext}
	if len(cases) != 0 {
		input.InvocationID = id
		for _, candidate := range cases {
			input.Results = append(input.Results, attributionprovider.BatchDecision{ID: candidate.ID, SelectedTaskIDs: []string{}, Confidence: "abstain", ReasonCode: "insufficient"})
		}
	}
	preview, err := TranslatePortDecisions(store, input)
	if err != nil {
		return fail(err)
	}
	// Capture each evidence's publication version before inference. A later
	// publisher may win the race; the store rejects our stale candidate set.
	publications := map[string]activitystore.ReconciliationCandidateSet{}
	for _, row := range preview {
		if _, ok := publications[row.EvidenceID]; ok {
			continue
		}
		key := activitystore.ReconciliationCandidateSet{ScopeID: scope, EvidenceID: row.EvidenceID, AlgorithmVersion: row.AlgorithmVersion, ModelID: model, PromptVersion: portPromptVersion, CandidateSetID: row.CandidateSetID, ContextID: row.ContextID, SourceID: row.SourceID, SourceCursor: row.SourceCursor, ScopeRevision: revision}
		key.ExpectedVersion, err = store.ReconciliationCandidateSetVersion(ctx, key)
		if err != nil {
			return fail(err)
		}
		publications[row.EvidenceID] = key
	}
	var exclusions struct {
		Counts map[string]int `json:"privacy_gate_exclusions"`
	}
	if err := json.Unmarshal(trace, &exclusions); err != nil {
		return fail(errors.New("private preflight trace invalid"))
	}
	// A previously published observation can lose all offers. Enumerate the
	// complete current source, not just this run's nonempty trace. If the
	// preflight withheld any activity for safety, an absent offer is not proof
	// of a removed candidate; retain the old generation and report partial.
	byEvidence := map[string]PortActivityEvidence{}
	for _, ev := range evidence {
		if _, duplicate := byEvidence[ev.ID]; duplicate {
			return fail(errors.New("ambiguous mapped evidence identity"))
		}
		byEvidence[ev.ID] = ev
	}
	withheld := 0
	for sourceID := range sourceHashes {
		if operation != nil && operation.Direct {
			break
		}
		prior, err := store.ListCurrentReconciliationPublications(ctx, sourceID, scope, input.AlgorithmVersion, model, portPromptVersion)
		if err != nil {
			return fail(err)
		}
		for _, old := range prior {
			if _, offered := publications[old.EvidenceID]; offered {
				continue
			}
			ev, mapped := byEvidence[old.EvidenceID]
			if !mapped && (live != nil || sqlitePage[sourceID]) {
				continue
			} // a different session or date page owns this publication
			if !mapped || ev.SourceID != sourceID {
				return fail(errors.New("previously published evidence not in complete mapped cohort"))
			}
			unsafe := false
			for reason, count := range exclusions.Counts {
				if count > 0 && reason != "insufficient_relevance_for_private_transmission" {
					unsafe = true
				}
			}
			if unsafe {
				// A withheld item cannot revoke its previous candidate set.
				// Keep it out of the write set. Independent verified offers can
				// still be published, with an explicit incomplete coverage signal.
				if !c.automatic {
					return fail(errors.New("unsafe preflight exclusions prevent empty-set supersession"))
				}
				withheld++
				continue
			}
			publications[old.EvidenceID] = activitystore.ReconciliationCandidateSet{ScopeID: scope, EvidenceID: old.EvidenceID, AlgorithmVersion: input.AlgorithmVersion, ModelID: model, PromptVersion: portPromptVersion, ExpectedVersion: old.Version, CandidateSetID: store.ScopedID("port-empty-set-v4", batchContext, old.EvidenceID), ContextID: batchContext, SourceID: sourceID, SourceCursor: ev.Cursor, ScopeRevision: revision}
		}
	}
	input.Results = nil
	return &attributionRunPublication{generic: c.generic, automatic: c.automatic, withheld: withheld, live: live, selection: c.prepare, store: store, input: input, publications: publications, query: query, cases: cases, fullCases: cases, model: model, sourceHashes: sourceHashes}, nil
}

// Bind measured usage first, but keep choices pending until the final physical
// source gate and decision translation have both succeeded.
func (p *attributionRunPublication) saveUsage(ctx context.Context, record portBatchRecord) error {
	batch, err := p.recordBatch(record)
	if err != nil || len(p.cases) == 0 {
		return err
	}
	return p.store.SaveAttributionUsage(ctx, batch)
}

func (p *attributionRunPublication) recordBatch(record portBatchRecord) (activitystore.AttributionBatch, error) {
	if len(p.cases) != 0 {
		if record.Model != p.model || record.WireSHA256 == "" || len(record.Results) != len(p.cases) {
			return activitystore.AttributionBatch{}, errors.New("batch result does not match the prepared request")
		}
		batch := p.query
		batch.Cases = make([]activitystore.AttributionBatchCase, len(p.query.Cases))
		for i, candidate := range p.query.Cases {
			batch.Cases[i] = activitystore.AttributionBatchCase{ID: candidate.ID, Offers: append([]activitystore.AttributionBatchOffer(nil), candidate.Offers...)}
		}
		batch.InputTokens, batch.OutputTokens = record.InputTokens, record.OutputTokens
		for i, decision := range record.Results {
			if decision.ID != p.cases[i].ID {
				return activitystore.AttributionBatch{}, errors.New("batch decision order differs from request")
			}
			selected := map[string]bool{}
			for _, alias := range decision.SelectedTaskIDs {
				selected[alias] = true
			}
			for j, alias := range p.cases[i].TaskOptions {
				task := p.input.Tasks[alias]
				choice := p.store.ScopedID("python-port-abstain-v4", batch.ContextID, batch.Cases[i].ID, task.TaskID)
				if selected[alias] {
					choice = task.TaskID
				}
				batch.Cases[i].Offers[j].ChoiceID = choice
			}
		}
		return batch, nil
	}
	return activitystore.AttributionBatch{}, nil
}

// Choices are committed only after translation and the last physical prewrite
// check; SaveAttributionBatch checks task revisions and promotes pending usage.
func (p *attributionRunPublication) saveBatch(ctx context.Context, record portBatchRecord) error {
	if len(p.cases) == 0 {
		return nil
	}
	batch, err := p.recordBatch(record)
	if err != nil {
		return err
	}
	if err := p.store.SaveAttributionBatch(ctx, batch); err != nil {
		return err
	}
	stored, ok, err := p.store.ReadAttributionBatch(ctx, p.query)
	if err != nil || !ok || stored.InputTokens != batch.InputTokens || stored.OutputTokens != batch.OutputTokens {
		return fmt.Errorf("batch usage and choices not durable: found=%t read=%v input_match=%t output_match=%t", ok, err, stored.InputTokens == batch.InputTokens, stored.OutputTokens == batch.OutputTokens)
	}
	return nil
}

func (p *attributionRunPublication) publish(ctx context.Context, record portBatchRecord, beforeWrite ...func() error) (int, error) {
	if err := p.saveUsage(ctx, record); err != nil {
		return 0, err
	}
	input := p.input
	input.Results = record.Results
	if len(p.reused) > 0 {
		fresh := map[string]attributionprovider.BatchDecision{}
		for _, d := range record.Results {
			fresh[d.ID] = d
		}
		input.Results = make([]attributionprovider.BatchDecision, 0, len(p.fullCases))
		for _, c := range p.fullCases {
			d, ok := fresh[c.ID]
			if !ok {
				d, ok = p.reused[c.ID]
			}
			if !ok {
				return 0, errors.New("missing incremental decision")
			}
			input.Results = append(input.Results, d)
		}
	}
	var trace struct {
		Offers map[string]map[string]json.RawMessage `json:"offers"`
	}
	if json.Unmarshal(input.Trace, &trace) != nil {
		return 0, errors.New("prepared offers unavailable")
	}
	input.Overrides = map[string]map[string]bool{}
	for alias, offers := range trace.Offers {
		evidence, ok := input.Evidence[alias]
		if !ok {
			return 0, errors.New("override evidence unavailable")
		}
		contextID := p.store.ScopedID("port-override-v4", input.ScopeID, evidence.ID)
		for taskAlias := range offers {
			task, ok := input.Tasks[taskAlias]
			if !ok {
				return 0, errors.New("override task unavailable")
			}
			candidateID := p.store.ScopedID("port-candidate-v4", evidence.ID, task.TaskID)
			decision, found, e := p.store.AttributionDecision(ctx, activitystore.AttributionPrediction{ContextID: contextID, CandidateID: candidateID, ModelID: input.ModelID, PromptVersion: input.PromptVersion, TaskRevision: task.Revision})
			if e != nil {
				return 0, e
			}
			if !found || !decision.Manual {
				continue
			}
			choice := decision.ChoiceID
			if choice != task.TaskID && choice != p.store.ScopedID("port-override-abstain-v4", contextID, candidateID) {
				return 0, errors.New("invalid candidate-scoped manual choice")
			}
			if input.Overrides[alias] == nil {
				input.Overrides[alias] = map[string]bool{}
			}
			input.Overrides[alias][taskAlias] = choice == task.TaskID
		}
	}
	input.retained = p.retained
	rows, err := TranslatePortDecisions(p.store, input)
	if err != nil {
		return 0, err
	}
	// Keep the original paid invocation and context for an unchanged case.
	// The complete batch context can change due to unrelated activity.
	if len(p.reused) > 0 {
		aliases := make(map[string]string, len(input.Evidence))
		for alias, ev := range input.Evidence {
			aliases[ev.ID] = alias
		}
		for i := range rows {
			row := &rows[i]
			alias := aliases[row.EvidenceID]
			if _, ok := p.reused[alias]; !ok {
				continue
			}
			modelOffer := false
			for taskAlias, raw := range trace.Offers[alias] {
				var offer struct {
					Status string `json:"status"`
				}
				if json.Unmarshal(raw, &offer) != nil {
					return 0, errors.New("prepared offer invalid")
				}
				if input.Tasks[taskAlias].TaskID == row.TaskID && offer.Status == "model_candidate" {
					modelOffer = true
					break
				}
			}
			original, ok := p.reusedBatch[alias]
			if !ok || original.ID == "" || original.ContextID == "" {
				return 0, errors.New("reused invocation unavailable")
			}
			if modelOffer {
				row.InvocationID = original.ID
			}
			row.ContextID = original.ContextID
			ids := make([]string, 0, len(trace.Offers[alias]))
			for taskAlias := range trace.Offers[alias] {
				ids = append(ids, taskAlias)
			}
			sort.Strings(ids)
			row.CandidateSetID = p.store.ScopedID("port-set-v4", original.ContextID, alias, strings.Join(ids, "\x00"))
			row.ID = p.store.ScopedID("port-decision-v4", row.ContextID, row.TaskID, row.CandidateSetID, strconv.FormatInt(row.TaskRevision, 10), strconv.FormatInt(row.ScopeRevision, 10), row.SourceCursor.Fingerprint, row.Outcome, strings.Join(row.Links, "\x00"), row.InvocationID)
			if p.priorPolicy[alias] {
				// A prior retrieval policy may still own the original row at this cursor.
				// Give this publication its own identity without copying the paid invocation.
				if row.Outcome != "abstained" || len(row.Links) > 0 {
					return 0, activitystore.ErrConflict
				}
				row.ID = p.store.ScopedID("port-replay-abstention", row.AlgorithmVersion, row.ID)
			}
			publication := p.publications[row.EvidenceID]
			publication.ContextID = row.ContextID
			publication.CandidateSetID = row.CandidateSetID
			p.publications[row.EvidenceID] = publication
		}
	}
	// A retained selection belongs to its original invocation. It never
	// enters a new provider response or borrows the new candidate list.
	for _, key := range p.retained {
		rows = append(rows, key.Decisions...)
		key.Decisions = nil
		p.publications[key.EvidenceID] = key
	}
	for _, row := range rows {
		publication, ok := p.publications[row.EvidenceID]
		if !ok || publication.CandidateSetID != row.CandidateSetID || publication.ContextID != row.ContextID || publication.SourceID != row.SourceID {
			return 0, errors.New("prepared candidate set changed before publication")
		}
		publication.Decisions = append(publication.Decisions, row)
		p.publications[row.EvidenceID] = publication
	}
	ids := make([]string, 0, len(p.publications))
	for id := range p.publications {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	sets := make([]activitystore.ReconciliationCandidateSet, 0, len(ids))
	published := 0
	for _, id := range ids {
		publication := p.publications[id]
		sets = append(sets, publication)
		published += len(publication.Decisions)
	}
	// Translation and manual-override lookups may be slow. Revalidate the
	// selected physical inputs after that work, at the database write boundary.
	if len(beforeWrite) != 0 && beforeWrite[0] != nil {
		if err := beforeWrite[0](); err != nil {
			return 0, err
		}
	}
	if err := p.saveBatch(ctx, record); err != nil {
		return 0, err
	}
	if err := p.store.PublishReconciliationCandidateSets(ctx, sets); err != nil {
		return 0, err
	}
	for _, id := range ids {
		publication := p.publications[id]
		publication.Decisions = nil // repeated publish reconstructs the same full set
		p.publications[id] = publication
	}
	for _, row := range rows {
		got, found, err := p.store.ReconciliationDecision(ctx, row)
		if err != nil || !found || got.ID != row.ID {
			return 0, errors.New("published decision read-back failed")
		}
	}
	return published, nil
}
