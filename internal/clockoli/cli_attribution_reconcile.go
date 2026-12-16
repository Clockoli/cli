package clockoli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attribution"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

// Tests replace this seam to measure calls and force failures. The Codex
// provider is created only after an explicit local experimental opt-in.
var reconciliationTestRunner attributionprovider.Runner = &attributionprovider.TestProvider{}

const reconcileModel = "synthetic-test-v1"
const reconcilePrompt = "local-categorical-v1"
const reconcileAlgorithm = "temporal-fts-exact-v1"

type reconciliationReport struct {
	State              string                      `json:"state"`
	Reason             string                      `json:"reason,omitempty"`
	Indexed            int                         `json:"indexed"`
	Candidates         int                         `json:"candidates"`
	Decisions          int                         `json:"decisions"`
	Abstained          int                         `json:"abstained"`
	UnsafeAbstained    int                         `json:"unsafe_abstained,omitempty"`
	RelevanceAbstained int                         `json:"relevance_abstained,omitempty"`
	Cached             int                         `json:"cached"`
	Calls              int                         `json:"provider_calls"`
	InputTokens        int64                       `json:"input_tokens,omitempty"`
	OutputTokens       int64                       `json:"output_tokens,omitempty"`
	LatencyMS          int64                       `json:"inference_latency_ms,omitempty"`
	ExactOnly          int                         `json:"exact_only,omitempty"`
	AtLimit            bool                        `json:"at_limit,omitempty"`
	Graph              string                      `json:"graph"`
	Explanations       []reconciliationExplanation `json:"explanations,omitempty"`
}

// All identifiers are keyed local digests. Never export native source IDs,
// prompts, task titles, URLs, or source paths in a preview.
type reconciliationExplanation struct {
	DecisionKey string `json:"decision_key"`
	TaskKey     string `json:"task_key"`
	Outcome     string `json:"outcome"`
	Category    string `json:"category"`
	LinkedTasks int    `json:"linked_tasks"`
}

func reconcileResult(out, diag io.Writer, r reconciliationReport, code int) int {
	if r.Graph == "" {
		r.Graph = "absent"
	}
	if json.NewEncoder(out).Encode(r) != nil {
		fmt.Fprintln(diag, "Unable to write reconciliation report")
		return 1
	}
	return code
}

type reconcileFlags struct {
	db, directory, source, relationships, login, destination, actorKind, actorID, provider, harness string
	codexExecutable, codexModel                                                                     string
	taskAllowlist, hermesUserAllowlist                                                              string
	complete, attested, ackCodexRisk                                                                bool
}

func parseReconcile(args []string) (reconcileFlags, bool) {
	var v reconcileFlags
	f := flag.NewFlagSet("attribution reconcile", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&v.db, "db", "", "")
	f.StringVar(&v.directory, "directory", "", "")
	f.StringVar(&v.source, "source", "", "")
	f.StringVar(&v.relationships, "relationships", "", "")
	f.StringVar(&v.login, "storage-login", "", "")
	f.StringVar(&v.destination, "destination", "", "")
	f.StringVar(&v.actorKind, "actor-kind", "", "")
	f.StringVar(&v.actorID, "actor-id", "", "")
	f.StringVar(&v.provider, "provider", "", "")
	f.StringVar(&v.codexExecutable, "codex-executable", "", "")
	f.StringVar(&v.codexModel, "codex-model", "", "")
	f.StringVar(&v.taskAllowlist, "task-allowlist", "", "")
	f.StringVar(&v.hermesUserAllowlist, "hermes-direct-user-allowlist", "", "")
	f.BoolVar(&v.ackCodexRisk, "ack-codex-read-only-risk", false, "")
	f.StringVar(&v.harness, "harness", "codex", "")
	f.BoolVar(&v.complete, "complete", false, "")
	f.BoolVar(&v.attested, "attest-unfiltered", false, "")
	ok := f.Parse(args) == nil && f.NArg() == 0 && filepath.IsAbs(v.db) && filepath.IsAbs(v.directory) && filepath.IsAbs(v.source) && (v.relationships == "" || filepath.IsAbs(v.relationships)) && v.login != "" && safeImportScopeValue(v.destination, 2048) && safeImportScopeValue(v.actorKind, 96) && safeImportScopeValue(v.actorID, 256) && v.complete && v.attested && (v.harness == "codex" || v.harness == "hermes")
	if v.provider == "test" {
		ok = ok && v.codexExecutable == "" && v.codexModel == "" && v.taskAllowlist == "" && v.hermesUserAllowlist == "" && !v.ackCodexRisk
	} else if v.provider == "codex" {
		ok = ok && filepath.IsAbs(v.codexExecutable) && filepath.IsAbs(v.taskAllowlist) && (v.hermesUserAllowlist == "" || v.harness == "hermes" && filepath.IsAbs(v.hermesUserAllowlist)) && v.codexModel != "" && len(v.codexModel) <= 64 && strings.IndexFunc(v.codexModel, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_')
		}) == -1 && v.ackCodexRisk
	} else {
		ok = false
	}
	return v, ok
}
func scopeID(s *activitystore.Store, v reconcileFlags) string {
	return s.ScopedID("clockoli-time-scope", v.destination, v.login, v.actorKind, v.actorID)
}
func reconcileFail(out, diag io.Writer, reason string, r reconciliationReport) int {
	r.State = "partial"
	r.Reason = reason
	return reconcileResult(out, diag, r, 1)
}

func runAttributionReconcile(args []string, out, diag io.Writer) int {
	v, ok := parseReconcile(args)
	if !ok {
		fmt.Fprintln(diag, "Reconcile requires absolute --db --directory --source, explicit scope, --complete --attest-unfiltered, and --provider test|codex; Codex requires absolute --codex-executable and --task-allowlist, --codex-model, and --ack-codex-read-only-risk")
		return 2
	}
	runner := reconciliationTestRunner
	model := reconcileModel
	prompt := reconcilePrompt
	if v.provider == "codex" {
		runner = &attributionprovider.Provider{Executable: v.codexExecutable, Model: v.codexModel}
		model = v.codexModel
		prompt = "codex-local-categorical-v1"
	}
	// Validate the whole authorized snapshot and actor before any writable open.
	snapshot, err := clockolitime.LoadDirectory(v.directory, v.login, clockolitime.Complete)
	if err != nil {
		return reconcileFail(out, diag, "invalid_snapshot", reconciliationReport{})
	}
	for _, r := range snapshot.Records {
		if r.ActorKind != v.actorKind || r.ActorID != v.actorID {
			return reconcileFail(out, diag, "actor_scope_mismatch", reconciliationReport{})
		}
	}
	allowedTasks, err := loadReconcileTaskAllowlist(v.taskAllowlist, snapshot)
	if err != nil {
		return reconcileFail(out, diag, "invalid_task_allowlist", reconciliationReport{})
	}
	edges, err := loadOfflineEdges(v.relationships, snapshot)
	if err != nil {
		return reconcileFail(out, diag, "invalid_relationships", reconciliationReport{Graph: "rejected"})
	}
	for _, edge := range edges {
		if allowedTasks != nil && (!allowedTasks[edge.FromURL] || !allowedTasks[edge.ToURL]) {
			return reconcileFail(out, diag, "invalid_relationships", reconciliationReport{Graph: "rejected"})
		}
	}
	canonical, err := filepath.EvalSymlinks(v.source)
	if err != nil {
		return reconcileFail(out, diag, "source_unavailable", reconciliationReport{})
	}
	typ := "jsonl"
	if v.harness == "hermes" {
		typ = "sqlite"
	}
	source := ai.LocalActivitySource{Harness: v.harness, Type: typ, Path: canonical}
	var curatedHermesUsers map[int64]bool
	var curatedSourceHash string
	if v.hermesUserAllowlist != "" {
		curatedHermesUsers, curatedSourceHash, err = loadCuratedHermesUsers(v.hermesUserAllowlist, canonical)
		if err != nil {
			return reconcileFail(out, diag, "invalid_hermes_attestation", reconciliationReport{})
		}
		prompt += "-curated-" + curatedSourceHash[:16]
	}
	ctx := context.Background()
	if v.harness == "hermes" {
		if _, err = ai.ReadLocalHermesDirectText(ctx, canonical); err != nil {
			return reconcileFail(out, diag, "source_read_or_limit", reconciliationReport{})
		}
	} else if _, _, err = readReconcileSource(ctx, source); err != nil {
		return reconcileFail(out, diag, "source_read_or_limit", reconciliationReport{})
	}
	s, err := activitystore.Open(ctx, attributionOptions(v.db))
	if err != nil {
		reason := "storage_unavailable"
		if errors.Is(err, activitystore.ErrUninitialized) {
			reason = "uninitialized"
		}
		return reconcileFail(out, diag, reason, reconciliationReport{})
	}
	defer s.Close() //nolint:errcheck
	scope := activitystore.TimeImportScope{Destination: v.destination, StorageLogin: v.login, ActorKind: v.actorKind, ActorID: v.actorID, CompleteIndexValidated: true}
	if err = s.ImportClockoliSnapshot(ctx, scope, snapshot); err != nil {
		return reconcileFail(out, diag, "import_failed", reconciliationReport{})
	}
	sourceID, err := s.SourceID(v.harness, typ, canonical)
	if err != nil {
		return reconcileFail(out, diag, "source_identity", reconciliationReport{})
	}
	cursor, exists, err := s.Cursor(ctx, sourceID)
	if err != nil {
		return reconcileFail(out, diag, "collector_incomplete", reconciliationReport{})
	}
	// A live Apply invalidates source-owned decisions even on an unchanged
	// cursor. Verify the full prefix first and collect only on genuine change.
	unchanged := false
	if v.harness == "codex" {
		_, observedCursor, readErr := readReconcileSource(ctx, source)
		if readErr != nil {
			return reconcileFail(out, diag, "source_read_or_limit", reconciliationReport{})
		}
		unchanged = exists && cursor.Status == "complete" && cursor.Offset == cursor.SourceSize && reconcileCursorMatches(observedCursor, cursor)
	}
	if !unchanged {
		complete := false
		for page := 0; page < 64; page++ {
			before, progressErr := reconciliationCollectionOffset(ctx, s, sourceID)
			if progressErr != nil {
				break
			}
			var collected activitycollect.Outcome
			var collectErr error
			if v.harness == "hermes" {
				collected, collectErr = activitycollect.CollectHermes(ctx, s, source)
			} else {
				collected, collectErr = activitycollect.Collect(ctx, s, source)
			}
			if collectErr == nil && collected.Status == "complete" {
				complete = true
				break
			}
			if v.harness != "codex" || collected.Status != "partial" || !errors.Is(collectErr, ai.ErrClockoliJSONLBudget) {
				break
			}
			after, progressErr := reconciliationCollectionOffset(ctx, s, sourceID)
			if progressErr != nil || after <= before {
				break
			}
		}
		if !complete {
			return reconcileFail(out, diag, "collector_incomplete", reconciliationReport{})
		}
		cursor, exists, err = s.Cursor(ctx, sourceID)
		if err != nil || !exists || cursor.Status != "complete" || cursor.Offset != cursor.SourceSize {
			return reconcileFail(out, diag, "collector_incomplete", reconciliationReport{})
		}
	}
	// The index writer independently verifies the complete EOF cursor under CAS.
	// Close this handle before the index command opens its own writable handle.
	if v.harness == "codex" {
		if err = s.Close(); err != nil {
			return reconcileFail(out, diag, "storage_unavailable", reconciliationReport{})
		}
		var discarded, internalDiag strings.Builder
		if runAttributionIndex([]string{"--db", v.db, "--harness", "codex", "--source", canonical}, &discarded, &internalDiag) != 0 {
			return reconcileFail(out, diag, "index_incomplete", reconciliationReport{})
		}
		s, err = activitystore.OpenExistingWritable(ctx, attributionOptions(v.db))
		if err != nil {
			return reconcileFail(out, diag, "storage_unavailable", reconciliationReport{})
		}
		defer s.Close() //nolint:errcheck
	}
	sid := scopeID(s, v)
	decisionID := func(parts ...string) string {
		if v.provider == "codex" {
			// A model or prompt change must not collide with an immutable
			// synthetic or previous Codex decision, even before cache lookup.
			parts = append(parts, model, prompt)
		}
		return s.ScopedID(parts[0], parts[1:]...)
	}
	revision, complete, err := s.TimeScopeRevision(ctx, sid)
	if err != nil || !complete {
		return reconcileFail(out, diag, "scope_incomplete", reconciliationReport{})
	}
	type taskMeta struct {
		task      attribution.Task
		revision  int64
		lastStart time.Time
	}
	tasks := map[string]taskMeta{}
	for _, r := range snapshot.Records {
		if allowedTasks != nil && !allowedTasks[r.URL] {
			continue
		}
		id := s.ScopedID("clockoli-time-task", sid, r.TaskKind, r.TaskID)
		if old, has := tasks[id]; has {
			if old.task.URL != r.URL || r.StartUTC.Equal(old.lastStart) && (old.task.Title != r.Title || old.task.Description != r.Description) {
				return reconcileFail(out, diag, "task_context_conflict", reconciliationReport{})
			}
			if r.StartUTC.Before(old.lastStart) {
				continue
			}
		}
		tasks[id] = taskMeta{task: attribution.Task{ID: id, Title: r.Title, Description: r.Description, URL: r.URL}, lastStart: r.StartUTC}
	}

	urlIDs := map[string]string{}
	for _, r := range snapshot.Records {
		if r.URL == "" || allowedTasks != nil && !allowedTasks[r.URL] {
			continue
		}
		id := s.ScopedID("clockoli-time-task", sid, r.TaskKind, r.TaskID)
		if prior := urlIDs[r.URL]; prior != "" && prior != id {
			return reconcileFail(out, diag, "relationship_identity_conflict", reconciliationReport{})
		}
		urlIDs[r.URL] = id
	}
	for _, edge := range edges {
		from, to := urlIDs[edge.FromURL], urlIDs[edge.ToURL]
		item := tasks[from]
		item.task.Relationships = append(item.task.Relationships, attribution.Relationship{TaskID: to, Type: edge.Type, Source: "github", Verified: true, ObservedMS: edge.ObservedMS, Strength: edge.Strength})
		tasks[from] = item
	}
	ids := make([]string, 0, len(tasks))
	for id := range tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	knownTasks := make(map[string]bool, len(ids))
	for _, id := range ids {
		knownTasks[id] = true
	}
	for _, id := range ids {
		t := tasks[id]
		text := strings.TrimSpace(attribution.SanitizeDirectUser(t.task.Title+" "+t.task.Description, 500))
		if text == "" {
			text = "untitled"
		}
		relationParts := []string{}
		for _, edge := range t.task.Relationships {
			relationParts = append(relationParts, edge.TaskID+":"+edge.Type+":"+strconv.FormatInt(edge.ObservedMS, 10)+":"+strconv.FormatFloat(edge.Strength, 'g', -1, 64))
		}
		sort.Strings(relationParts)
		text += " " + s.ScopedID("reconcile-relations-v1", relationParts...)
		previous, _, e := s.AttributionTaskRevision(ctx, id)
		if e != nil {
			return reconcileFail(out, diag, "task_read", reconciliationReport{})
		}
		rev, e := s.UpsertAttributionTask(ctx, activitystore.AttributionTask{ID: id, Text: text}, previous)
		if e != nil {
			return reconcileFail(out, diag, "task_index", reconciliationReport{})
		}
		t.revision = rev
		tasks[id] = t
	}
	// Re-read the explicit source. Hermes has no native turn boundaries and
	// only the classified direct-user snippet is eligible for attribution.
	byEvidence := map[string]ai.CodexDirectUserContext{}
	indexed := map[string]bool{}
	ineligible := map[string]bool{}
	if v.harness == "hermes" {
		titles := make([]string, 0, len(ids))
		for _, id := range ids {
			titles = append(titles, tasks[id].task.Title)
		}
		hermes, e := readHermesReconcile(ctx, s, source, sourceID, cursor, hermesTaskTerms(titles), curatedHermesUsers)
		if e != nil {
			limited := errors.Is(e, ai.ErrHermesDirectTextBudget) || errors.Is(e, errHermesReconcileLimit)
			return reconcileFail(out, diag, "source_read_or_limit", reconciliationReport{AtLimit: limited})
		}
		if v.hermesUserAllowlist != "" {
			_, currentHash, e := loadCuratedHermesUsers(v.hermesUserAllowlist, canonical)
			if e != nil || currentHash != curatedSourceHash {
				return reconcileFail(out, diag, "invalid_hermes_attestation", reconciliationReport{})
			}
		}
		items := make([]activitystore.IndexedActivity, 0, len(hermes))
		for _, c := range hermes {
			if !c.IndependentHuman {
				ineligible[c.ID] = true
				continue
			}
			byEvidence[c.ID] = ai.CodexDirectUserContext{Text: c.Text, TimestampMS: c.TimestampMS}
			if c.Text == "" {
				continue
			}
			key := s.ScopedID("attribution-hermes-user", sourceID, c.ID)
			indexed[key] = true
			items = append(items, activitystore.IndexedActivity{ID: key, Text: c.Text})
		}
		if err := s.ReplaceIndexedActivities(ctx, sourceID, cursor, items); err != nil {
			return reconcileFail(out, diag, "index_incomplete", reconciliationReport{})
		}
	} else {
		records, readCursor, e := readReconcileSource(ctx, source)
		if e != nil {
			return reconcileFail(out, diag, "source_read_or_limit", reconciliationReport{AtLimit: true})
		}
		if !reconcileCursorMatches(readCursor, cursor) {
			return reconcileFail(out, diag, "source_changed", reconciliationReport{})
		}
		for _, c := range ai.CodexDirectUserContextsIncludingEchoes(sourceID, records) {
			id := s.ScopedID("observation", sourceID, strconv.FormatInt(c.Offset, 10), "message", "user")
			byEvidence[id] = c
			if !c.Duplicate && c.Text != "" {
				indexed[s.ScopedID("attribution-codex-user", sourceID, strconv.FormatInt(c.Offset, 10))] = true
			}
		}
	}
	result := reconciliationReport{State: "complete", Indexed: len(indexed), Graph: "absent"}
	// Fail before inference if an older, unversioned diagnostic publication
	// cannot be superseded safely. The new API cannot silently adopt it.
	if _, err := s.ListCurrentReconciliationPublications(ctx, sourceID, sid, reconcileAlgorithm, model, prompt); err != nil {
		return reconcileFail(out, diag, "publication_version", result)
	}
	if v.relationships != "" {
		// The direct-user reader redacts URLs; loading offline edges alone does
		// not establish an exact source anchor or prove graph traversal.
		result.Graph = "offline_edges_loaded_no_exact_anchor"
	}
	obs := []activitystore.ReconciliationObservation{}
	stamp, lastID := int64(0), ""
	for {
		batch, e := s.ListReconciliationObservations(ctx, stamp, lastID, 100)
		if e != nil {
			return reconcileFail(out, diag, "observation_read", result)
		}
		for _, o := range batch {
			if o.SourceID == sourceID && o.Kind == "message" && o.Role == "user" {
				obs = append(obs, o)
			}
		}
		if len(batch) < 100 {
			break
		}
		stamp, lastID = batch[len(batch)-1].TimestampMS, batch[len(batch)-1].ID
	}
	if v.harness == "codex" && len(obs) > len(byEvidence) {
		result.AtLimit = true
		return reconcileFail(out, diag, "evidence_mismatch", result)
	}
	relevanceTasks := make([]attribution.Task, 0, len(ids))
	for _, id := range ids {
		relevanceTasks = append(relevanceTasks, tasks[id].task)
	}
	for _, o := range obs {
		if ineligible[o.ID] {
			continue
		}
		c, has := byEvidence[o.ID]
		if o.SourceCursor != cursor || v.harness == "codex" && (!has || c.TimestampMS != o.TimestampMS) {
			return reconcileFail(out, diag, "evidence_mismatch", result)
		}
		if !has || c.TimestampMS != o.TimestampMS {
			return reconcileFail(out, diag, "evidence_mismatch", result)
		}
		publication := activitystore.ReconciliationCandidateSet{ScopeID: sid, EvidenceID: o.ID, AlgorithmVersion: reconcileAlgorithm, ModelID: model, PromptVersion: prompt, SourceID: sourceID, SourceCursor: cursor, ScopeRevision: revision}
		version, versionErr := s.ReconciliationCandidateSetVersion(ctx, publication)
		if versionErr != nil {
			return reconcileFail(out, diag, "publication_version", result)
		}
		publication.ExpectedVersion = version
		publish := func(rows []activitystore.ReconciliationDecision) error {
			if len(rows) == 0 {
				return errors.New("empty diagnostic candidate set")
			}
			current := publication
			current.CandidateSetID, current.ContextID = rows[0].CandidateSetID, rows[0].ContextID
			current.Decisions = rows
			return s.PublishReconciliationCandidateSet(ctx, current)
		}
		if v.provider == "codex" && c.Text != "" {
			exact := false
			for _, ref := range c.ActionReferences {
				if urlIDs[ref] != "" {
					exact = true
					break
				}
			}
			c.Text = reconcileTaskRelevantExcerpt(c.Text, relevanceTasks, exact)
			if c.Text == "" {
				c.Text = ""
				c.ActionReferences = nil
				result.RelevanceAbstained++
			}
		}
		if c.Text == "" {
			// A Hermes direct-user row without a task-term snippet or a
			// duplicated Codex echo cannot be independently assigned. Preserve
			// an abstention rather than silently dropping its observation.
			if len(ids) == 0 {
				continue
			}
			anchor := tasks[ids[0]]
			contextID := s.ScopedID("reconcile-no-evidence-context", sourceID, o.ID, strconv.FormatInt(cursor.Generation, 10), cursor.Fingerprint)
			d := activitystore.ReconciliationDecision{ID: decisionID("reconcile-no-evidence", contextID, ids[0], strconv.FormatInt(revision, 10), strconv.FormatInt(anchor.revision, 10)), EvidenceID: o.ID, ContextID: contextID, TaskID: ids[0], CandidateID: s.ScopedID("reconcile-no-evidence-candidate", o.ID), CandidateSetID: s.ScopedID("reconcile-no-evidence-set"), ModelID: model, PromptVersion: prompt, AlgorithmVersion: reconcileAlgorithm, TaskRevision: anchor.revision, ScopeID: sid, ScopeRevision: revision, SourceID: sourceID, SourceCursor: cursor, Category: "unknown", Outcome: "abstained"}
			_, cached, cacheErr := s.ReconciliationDecision(ctx, d)
			if cacheErr != nil {
				return reconcileFail(out, diag, "cache_read", result)
			}
			if cached {
				result.Cached++
				continue
			}
			if err := publish([]activitystore.ReconciliationDecision{d}); err != nil {
				return reconcileFail(out, diag, "publication_conflict", result)
			}
			result.Decisions++
			result.Abstained++
			continue
		}
		intervals, e := s.ReconciliationIntervals(ctx, sid, o.TimestampMS, 100)
		if e != nil {
			result.AtLimit = true
			return reconcileFail(out, diag, "interval_limit", result)
		}
		active := map[string]bool{}
		for _, entry := range intervals {
			if entry.StartMS <= o.TimestampMS && entry.EndMS > o.TimestampMS {
				active[entry.TaskID] = true
			}
		}
		// Pre-issue/outside-timer requests can still carry exact or lexical evidence.
		selected := []attribution.Task{}
		fts := map[string]map[string]int{o.ID: {}}
		exactOnly := false
		exactIDs := map[string]bool{}
		for _, ref := range c.ActionReferences {
			if id := urlIDs[ref]; id != "" {
				exactIDs[id] = true
			}
		}
		ranks, truncated, e := rankedTokenTasks(ctx, s, c.Text, knownTasks)
		if truncated && len(exactIDs) > 0 {
			// A generic word may match the whole catalog. A validated direct
			// instruction remains deterministically resolvable without it.
			ranks = map[string]int{}
			truncated = false
			exactOnly = true
		}
		if e != nil || truncated {
			result.AtLimit = truncated
			return reconcileFail(out, diag, "task_search", result)
		}
		fts[o.ID] = ranks
		selectedIDs := make(map[string]bool, len(ranks)+len(active)+len(c.ActionReferences))
		for id := range ranks {
			selectedIDs[id] = true
		}
		for id := range active {
			selectedIDs[id] = true
		}
		for id := range exactIDs {
			selectedIDs[id] = true
		}
		if len(selectedIDs) > 20 && len(exactIDs) > 0 {
			// Do not let a broad lexical fan-out suppress an exact request.
			// Other tasks require independently bounded evidence in a later
			// observation; never automatically assign graph neighbors.
			selectedIDs = exactIDs
			exactOnly = true
		}
		if exactOnly {
			result.ExactOnly++
		}
		if len(selectedIDs) > 200 {
			result.AtLimit = true
			return reconcileFail(out, diag, "candidate_search_limit", result)
		}
		for _, id := range ids {
			if selectedIDs[id] {
				selected = append(selected, tasks[id].task)
			}
		}
		a := attribution.Activity{ID: o.ID, TimestampMS: o.TimestampMS, RequestChunks: []string{c.Text}, ActionReferences: c.ActionReferences, ActiveTaskIDs: active, Partial: c.Truncated}
		candidates, _, e := attribution.Rank(selected, []attribution.Activity{a}, fts, 100)
		if e != nil {
			return reconcileFail(out, diag, "rank_failed", result)
		}
		// A no-candidate observation is a durable abstention, not silently
		// discarded. The first sorted scope task is a schema anchor only: no
		// task link or claim of work is created, and no provider is invoked.
		if len(candidates) == 0 {
			if len(ids) == 0 {
				continue
			}
			anchor := tasks[ids[0]]
			contextID := s.ScopedID("reconcile-context", sourceID, o.ID, c.Text, strconv.FormatInt(cursor.Generation, 10), cursor.Fingerprint)
			setID := s.ScopedID("reconcile-candidate-set", "empty")
			d := activitystore.ReconciliationDecision{ID: decisionID("reconcile-no-candidate", contextID, ids[0], strconv.FormatInt(revision, 10), strconv.FormatInt(anchor.revision, 10)), EvidenceID: o.ID, ContextID: contextID, TaskID: ids[0], CandidateID: s.ScopedID("reconcile-empty-candidate", o.ID), CandidateSetID: setID, ModelID: model, PromptVersion: prompt, AlgorithmVersion: reconcileAlgorithm, TaskRevision: anchor.revision, ScopeID: sid, ScopeRevision: revision, SourceID: sourceID, SourceCursor: cursor, Category: "unknown", Outcome: "abstained"}
			_, cached, cacheErr := s.ReconciliationDecision(ctx, d)
			if cacheErr != nil {
				return reconcileFail(out, diag, "cache_read", result)
			}
			if cached {
				result.Cached++
				continue
			}
			if err := publish([]activitystore.ReconciliationDecision{d}); err != nil {
				return reconcileFail(out, diag, "publication_conflict", result)
			}
			result.Decisions++
			result.Abstained++
			continue
		}
		if len(candidates) > 20 {
			result.AtLimit = true
			return reconcileFail(out, diag, "candidate_limit", result)
		}
		for _, candidate := range candidates {
			for _, evidence := range candidate.Evidence {
				if evidence == "verified_github_relationship" {
					result.Graph = "offline_edges_traversed"
				}
			}
		}
		result.Candidates += len(candidates)
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].TaskID < candidates[j].TaskID })
		setParts := []string{}
		for _, x := range candidates {
			setParts = append(setParts, x.TaskID, strconv.FormatInt(tasks[x.TaskID].revision, 10))
		}
		setID := s.ScopedID("reconcile-candidate-set", setParts...)
		contextID := s.ScopedID("reconcile-context", sourceID, o.ID, c.Text, strconv.FormatInt(cursor.Generation, 10), cursor.Fingerprint)
		keys := []activitystore.ReconciliationDecision{}
		allCached := true
		for _, x := range candidates {
			t := tasks[x.TaskID]
			d := activitystore.ReconciliationDecision{ID: decisionID("reconcile-decision", contextID, x.TaskID, setID, strconv.FormatInt(revision, 10), strconv.FormatInt(t.revision, 10), cursor.Fingerprint), EvidenceID: o.ID, ContextID: contextID, TaskID: x.TaskID, CandidateID: s.ScopedID("reconcile-candidate", o.ID, x.TaskID), CandidateSetID: setID, ModelID: model, PromptVersion: prompt, AlgorithmVersion: reconcileAlgorithm, TaskRevision: t.revision, ScopeID: sid, ScopeRevision: revision, SourceID: sourceID, SourceCursor: cursor}
			_, found, e := s.ReconciliationDecision(ctx, d)
			if e != nil {
				return reconcileFail(out, diag, "cache_read", result)
			}
			if !found {
				allCached = false
			}
			keys = append(keys, d)
		}
		if allCached {
			result.Cached += len(keys)
			continue
		}
		chosen := map[string]bool{}
		for _, x := range candidates {
			for _, evidence := range x.Evidence {
				if evidence == "direct_url_instruction" {
					chosen[x.TaskID] = true
				}
			}
		}
		invocation := ""
		if len(chosen) == 0 {
			offered := []attributionprovider.Candidate{}
			for _, x := range candidates {
				t := tasks[x.TaskID]
				offered = append(offered, attributionprovider.Candidate{ID: x.TaskID, Label: attributionprovider.NormalizeSafeText(attribution.SanitizeDirectUser(t.task.Title, 120), 120), Description: attributionprovider.NormalizeSafeText(attribution.SanitizeDirectUser(t.task.Description, 400), 400)})
			}
			timeout := 15 * time.Second
			if v.provider == "codex" {
				timeout = 2 * time.Minute
			}
			request := attributionprovider.Request{Consent: true, EvidenceID: o.ID, Activity: attributionprovider.NormalizeSafeText(c.Text, 2048), Candidates: offered, Timeout: timeout}
			if v.provider == "codex" && attributionprovider.InvalidReason(request) != "" {
				// Preserve the evidence and its cache identity without sending
				// unsafe context to the model or charging an invocation.
				result.UnsafeAbstained++
				for i := range keys {
					keys[i].Category = "unknown"
					keys[i].Outcome = "abstained"
					result.Abstained++
				}
				if e := publish(keys); e != nil {
					return reconcileFail(out, diag, "publication_conflict", result)
				}
				result.Decisions += len(keys)
				continue
			}
			// The prediction ledger is the durable post-inference outbox. Its
			// opaque context binds the exact source, scope and candidate revisions;
			// never reuse a choice for a changed snapshot or candidate set.
			publicationContext := s.ReconciliationInvocationContext(keys[0])
			abstainID := s.ScopedID("reconcile-abstention-v1", publicationContext)
			predictions := make([]activitystore.AttributionPrediction, 0, len(keys))
			for _, key := range keys {
				predictions = append(predictions, activitystore.AttributionPrediction{ContextID: publicationContext, CandidateID: key.TaskID, ModelID: model, PromptVersion: prompt, TaskRevision: key.TaskRevision})
			}
			stored, found, lookupErr := s.ReconciliationInvocation(ctx, publicationContext, model, prompt, predictions)
			if lookupErr != nil {
				return reconcileFail(out, diag, "invocation_conflict", result)
			}
			if found {
				invocation = stored.ID
				for _, prediction := range stored.Predictions {
					switch prediction.ChoiceID {
					case prediction.CandidateID:
						chosen[prediction.CandidateID] = true
					case abstainID:
					default:
						return reconcileFail(out, diag, "invocation_conflict", result)
					}
				}
			} else {
				// One ledger identity per actual call; never fabricate a replay
				// from usage alone or reuse an identity for another invocation.
				var nonce [16]byte
				if _, e := rand.Read(nonce[:]); e != nil {
					return reconcileFail(out, diag, "invocation_identity", result)
				}
				invocation = s.ScopedID("reconcile-invocation", publicationContext, hex.EncodeToString(nonce[:]))
				response, runErr := runner.Run(ctx, request)
				result.Calls++
				if runErr != nil {
					reason := "provider_rejected_or_failed"
					if v.provider == "codex" {
						switch {
						case errors.Is(runErr, attributionprovider.ErrInvalidRequest):
							reason = "provider_input_rejected"
							if field := attributionprovider.InvalidReason(request); field != "" {
								reason += "_" + field
							}
						case errors.Is(runErr, attributionprovider.ErrInvalidOutput):
							reason = "provider_invalid_output"
						case errors.Is(runErr, attributionprovider.ErrUnavailable):
							reason = "provider_unavailable"
						case errors.Is(runErr, context.DeadlineExceeded):
							reason = "provider_timeout"
						case errors.Is(runErr, attributionprovider.ErrFailed):
							reason = "provider_execution_failed"
						}
					}
					return reconcileFail(out, diag, reason, result)
				}
				result.InputTokens += response.InputTokens
				result.OutputTokens += response.OutputTokens
				result.LatencyMS += response.Latency.Milliseconds()
				for _, id := range response.Selections {
					chosen[id] = true
				}
				if (response.Decision == attributionprovider.DecisionMatched) != (len(chosen) > 0) || len(chosen) != len(response.Selections) || response.Decision != attributionprovider.DecisionMatched && response.Decision != attributionprovider.DecisionAbstain && response.Decision != attributionprovider.DecisionNoTask {
					return reconcileFail(out, diag, "provider_invalid", result)
				}
				for id := range chosen {
					found := false
					for _, x := range offered {
						if x.ID == id {
							found = true
							break
						}
					}
					if !found {
						return reconcileFail(out, diag, "provider_invalid", result)
					}
				}
				for i := range predictions {
					predictions[i].ChoiceID = abstainID
					if chosen[predictions[i].CandidateID] {
						predictions[i].ChoiceID = predictions[i].CandidateID
					}
				}
				if e = s.SaveAttributionInvocation(ctx, activitystore.AttributionInvocation{ID: invocation, ContextID: publicationContext, ModelID: model, PromptVersion: prompt, InputTokens: response.InputTokens, OutputTokens: response.OutputTokens, Predictions: predictions}); e != nil {
					return reconcileFail(out, diag, "invocation_conflict", result)
				}
			}
		}
		for i := range keys {
			keys[i].InvocationID = invocation
			if invocation != "" {
				keys[i].InvocationContextID = s.ReconciliationInvocationContext(keys[i])
			}
			if chosen[keys[i].TaskID] {
				// Synthetic selections are not semantic evidence. A validated
				// Codex selection is model-derived, not independent ground truth.
				keys[i].Category = "unknown"
				if invocation == "" {
					keys[i].Category = "explicit"
				} else if v.provider == "codex" {
					keys[i].Category = "semantic"
				}
				keys[i].Outcome = "linked"
				keys[i].Links = []string{keys[i].TaskID}
			} else {
				keys[i].Category = "unknown"
				keys[i].Outcome = "abstained"
				result.Abstained++
			}
		}
		if e = publish(keys); e != nil {
			return reconcileFail(out, diag, "publication_conflict", result)
		}
		result.Decisions += len(keys)
	}
	if err := s.AckReconciledTimeInvalidations(ctx, sid, revision, sourceID, cursor); err != nil {
		return reconcileFail(out, diag, "invalidation_conflict", result)
	}
	return reconcileResult(out, diag, result, 0)
}

// A complete time snapshot still validates and imports in its entirety; this
// allowlist limits only the task metadata eligible for experimental inference.
func loadReconcileTaskAllowlist(path string, snapshot clockolitime.AttributionSnapshot) (map[string]bool, error) {
	if path == "" {
		return nil, nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16384 || privatefs.Perm(path, info)&0077 != 0 {
		return nil, errors.New("invalid task allowlist")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("invalid task allowlist")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("task allowlist changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, 16385))
	if err != nil || len(data) > 16384 {
		return nil, errors.New("invalid task allowlist")
	}
	var payload struct {
		URLs []string `json:"urls"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&payload) != nil || dec.Decode(new(any)) != io.EOF || len(payload.URLs) == 0 || len(payload.URLs) > 20 {
		return nil, errors.New("invalid task allowlist")
	}
	available := make(map[string]bool, len(snapshot.Records))
	for _, r := range snapshot.Records {
		available[r.URL] = true
	}
	allowed := make(map[string]bool, len(payload.URLs))
	for _, url := range payload.URLs {
		if url == "" || !available[url] || allowed[url] {
			return nil, errors.New("invalid task allowlist")
		}
		allowed[url] = true
	}
	return allowed, nil
}

type offlineEdge struct {
	FromURL    string  `json:"from_url"`
	ToURL      string  `json:"to_url"`
	Type       string  `json:"type"`
	Source     string  `json:"source"`
	Verified   bool    `json:"verified"`
	ObservedMS int64   `json:"observed_ms"`
	Strength   float64 `json:"strength"`
}

// Offline graph input is bounded, explicit, directed and restricted to known
// snapshot URLs. Its verification marker is an operator assertion, not a live
// GitHub check. No graph is inferred when this file is absent.
func loadOfflineEdges(path string, snapshot clockolitime.AttributionSnapshot) ([]offlineEdge, error) {
	if path == "" {
		return nil, nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
		return nil, errors.New("invalid graph file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("invalid graph file")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("graph changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, 65537))
	if err != nil || len(data) > 65536 {
		return nil, errors.New("graph limit")
	}
	var payload struct {
		Edges []offlineEdge `json:"edges"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&payload) != nil || dec.Decode(new(any)) != io.EOF || len(payload.Edges) > 100 {
		return nil, errors.New("invalid graph")
	}
	known := map[string]bool{}
	for _, r := range snapshot.Records {
		if r.URL != "" {
			known[r.URL] = true
		}
	}
	seen := map[string]bool{}
	for _, edge := range payload.Edges {
		key := edge.FromURL + "\x00" + edge.ToURL + "\x00" + edge.Type
		if !known[edge.FromURL] || !known[edge.ToURL] || edge.FromURL == edge.ToURL || seen[key] || edge.Source != "github" || !edge.Verified || edge.ObservedMS <= 0 || edge.Strength <= 0 || edge.Strength > 1 || math.IsNaN(edge.Strength) || math.IsInf(edge.Strength, 0) || edge.Type != "references" && edge.Type != "closes" && edge.Type != "review_of" {
			return nil, errors.New("invalid graph edge")
		}
		seen[key] = true
	}
	return payload.Edges, nil
}

func rankedTokenTasks(ctx context.Context, s *activitystore.Store, text string, eligible map[string]bool) (map[string]int, bool, error) {
	words := strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	seen := map[string]bool{}
	ranks := map[string]int{}
	for _, word := range words {
		word = strings.ToLower(word)
		if seen[word] {
			continue
		}
		seen[word] = true
		if len(seen) > 512 || len(word) > 256 {
			return nil, true, nil
		}
		var hits []activitystore.RankedTaskHit
		var truncated bool
		var err error
		if len(eligible) > 0 && len(eligible) <= 20 {
			ids := make([]string, 0, len(eligible))
			for id := range eligible {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			hits, truncated, err = s.SearchRankedAttributionTasksEligible(ctx, word, 100, ids)
		} else {
			hits, truncated, err = s.SearchRankedAttributionTasks(ctx, word, 100, nil)
		}
		if err != nil || truncated {
			return nil, truncated, err
		}
		for _, hit := range hits {
			if (eligible == nil || eligible[hit.ID]) && (ranks[hit.ID] == 0 || ranks[hit.ID] > hit.Rank) {
				ranks[hit.ID] = hit.Rank
			}
		}
	}
	return ranks, false, nil
}

func reconcileCursorMatches(read ai.ClockoliJSONLCursor, stored activitystore.CursorState) bool {
	return read.Offset == stored.Offset && read.SourceSize == stored.SourceSize && read.PrefixSHA256 == stored.Fingerprint && read.SourceID == stored.SourceIdentity
}

func readReconcileSource(ctx context.Context, source ai.LocalActivitySource) ([]ai.CodexDirectUserRecord, ai.ClockoliJSONLCursor, error) {
	var records []ai.CodexDirectUserRecord
	cursor := ai.ClockoliJSONLCursor{}
	for {
		page, err := ai.ReadCodexDirectUserContext(ctx, source, cursor)
		if page.Reset || len(records)+len(page.Records) > 10000 || err != nil && !errors.Is(err, ai.ErrClockoliJSONLBudget) {
			return nil, ai.ClockoliJSONLCursor{}, errors.New("source incomplete")
		}
		records = append(records, page.Records...)
		if !page.Partial {
			if err != nil {
				return nil, ai.ClockoliJSONLCursor{}, errors.New("source incomplete")
			}
			return records, page.Cursor, nil
		}
		if page.Cursor.Offset <= cursor.Offset {
			return nil, ai.ClockoliJSONLCursor{}, errors.New("source incomplete")
		}
		cursor = page.Cursor
	}
}

func runAttributionPreview(args []string, out, diag io.Writer) int {
	if len(args) == 0 {
		ctx := context.Background()
		store, err := activitystore.OpenExisting(ctx, activitystore.Options{})
		if errors.Is(err, activitystore.ErrUninitialized) {
			return reconcileResult(out, diag, reconciliationReport{State: "uninitialized"}, 0)
		}
		if err != nil {
			return reconcileFail(out, diag, "storage_unavailable", reconciliationReport{})
		}
		store.Close()
		return reconcileFail(out, diag, "account_scope_unavailable", reconciliationReport{})
	}
	f := flag.NewFlagSet("attribution preview", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var v reconcileFlags
	f.StringVar(&v.db, "db", "", "")
	f.StringVar(&v.login, "storage-login", "", "")
	f.StringVar(&v.destination, "destination", "", "")
	f.StringVar(&v.actorKind, "actor-kind", "", "")
	f.StringVar(&v.actorID, "actor-id", "", "")
	if f.Parse(args) != nil || f.NArg() != 0 || !filepath.IsAbs(v.db) || v.login == "" || !safeImportScopeValue(v.destination, 2048) || !safeImportScopeValue(v.actorKind, 96) || !safeImportScopeValue(v.actorID, 256) {
		fmt.Fprintln(diag, "Preview requires --db and explicit time scope")
		return 2
	}
	ctx := context.Background()
	s, e := activitystore.OpenExisting(ctx, attributionOptions(v.db))
	if e != nil {
		return reconcileFail(out, diag, "storage_unavailable", reconciliationReport{})
	}
	defer s.Close() //nolint:errcheck
	decisions, atLimit, e := s.ListReconciliationDecisions(ctx, scopeID(s, v), 100)
	if e != nil {
		return reconcileFail(out, diag, "preview_unavailable", reconciliationReport{})
	}
	r := reconciliationReport{State: "complete", Decisions: len(decisions), AtLimit: atLimit}
	if atLimit {
		r.State, r.Reason = "partial", "preview_bounded"
	}
	for _, d := range decisions {
		r.Explanations = append(r.Explanations, reconciliationExplanation{DecisionKey: d.ID, TaskKey: d.TaskID, Outcome: d.Outcome, Category: d.Category, LinkedTasks: len(d.Links)})
		if d.Outcome == "abstained" {
			r.Abstained++
		}
	}
	return reconcileResult(out, diag, r, 0)
}
