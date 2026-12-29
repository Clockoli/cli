package clockoli

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/pkg/ai"
)

// A provider excerpt and the ranking of competing tasks are projections.
// Compare the complete native instruction projection and its own preceding
// events before reusing a paid decision across retrieval changes.
type projectedRequest struct {
	Agent, Logical, UTC, Start, End, Status, Turn, Title, Repo, Branch, Chunks, Refs string
	Partial                                                                          int
	Prior                                                                            string
}
type requestIndex map[string]projectedRequest

func readRequestIndex(ctx context.Context, root string) (requestIndex, error) {
	path := filepath.Join(root, "port", "activity.sqlite")
	if err := ai.CheckHermesSourceSealed(path); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: sqliteURIPath(path), RawQuery: "immutable=1&mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT activity_alias,agent,logical_alias,utc,ifnull(native_start,''),ifnull(native_end,''),native_status,ifnull(native_turn_alias,''),ifnull(title,''),ifnull(repository,''),ifnull(branch,''),chunks_json,typed_refs_json,partial,prior_events_json FROM activities LIMIT 8193`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := requestIndex{}
	for rows.Next() {
		var alias string
		var v projectedRequest
		if err = rows.Scan(&alias, &v.Agent, &v.Logical, &v.UTC, &v.Start, &v.End, &v.Status, &v.Turn, &v.Title, &v.Repo, &v.Branch, &v.Chunks, &v.Refs, &v.Partial, &v.Prior); err != nil {
			return nil, err
		}
		if _, dup := out[alias]; dup || len(out) >= 8192 {
			return nil, activitystore.ErrConflict
		}
		out[alias] = v
	}
	return out, rows.Err()
}
func sameNativeRequest(a, b requestIndex, left, right string) bool {
	x, ok := a[left]
	y, found := b[right]
	if !ok || !found || x.Agent != y.Agent || x.Agent != "codex" && x.Agent != "hermes" {
		return false
	}
	var old, now []string
	if json.Unmarshal([]byte(x.Prior), &old) != nil || json.Unmarshal([]byte(y.Prior), &now) != nil || len(old) != len(now) {
		return false
	}
	x.Prior = ""
	y.Prior = ""
	if !sameProjection(x, y) {
		return false
	}
	for i, id := range old {
		p, present := a[id]
		q, there := b[now[i]]
		p.Prior = ""
		q.Prior = ""
		if !present || !there || !sameProjection(p, q) {
			return false
		}
	}
	return true
}

// Old Codex workspaces retained 21 leading and 11 trailing clauses
// and omitted fragments under five characters. Compare their exact
// projection only where callers also verify the sealed native byte prefix.
// Never use this for mutable SQLite evidence or to reuse a changed wire.
func sameProjection(old, now projectedRequest) bool {
	if old == now {
		return true
	}
	if old.Agent != "codex" || now.Agent != "codex" {
		return false
	}
	var a, b []string
	if json.Unmarshal([]byte(old.Chunks), &a) != nil || json.Unmarshal([]byte(now.Chunks), &b) != nil || len(a) == 0 {
		return false
	}
	if len(b) > 32 {
		b = append(b[:21:21], b[len(b)-11:]...)
		now.Partial = 1
	}
	b = slices.DeleteFunc(b, func(s string) bool { return utf8.RuneCountInString(s) < 5 })
	if !slices.Equal(a, b) {
		return false
	}
	now.Chunks = old.Chunks
	return old == now
}

type taskManifest struct {
	Tasks map[string]struct {
		URL       string
		Titles    []string
		Intervals []struct{ Start, End string }
	}
}
type taskProjectionProof struct {
	taskManifest
	Graph string `json:"graph_sha256"`
}

func readTaskProof(root string) (p taskProjectionProof) {
	raw, err := runPrivateJSON(filepath.Join(root, "manifest.json"))
	if err != nil || json.Unmarshal(raw, &p.taskManifest) != nil {
		return taskProjectionProof{}
	}
	// The sealed ranking file may be tens of MiB. Its graph digest is
	// in the header, before the large task list.
	path := filepath.Join(root, "port", "batch", "retrieval-frozen-v2.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info)&0077 != 0 {
		return taskProjectionProof{}
	}
	f, err := os.Open(path)
	if err != nil {
		return taskProjectionProof{}
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 8192))
	if tok, e := dec.Token(); e != nil || tok != json.Delim('{') {
		return taskProjectionProof{}
	}
	for dec.More() {
		key, e := dec.Token()
		if e != nil {
			break
		}
		if key == "graph_sha256" {
			if dec.Decode(&p.Graph) != nil {
				return taskProjectionProof{}
			}
			return p
		}
		var discard json.RawMessage
		if dec.Decode(&discard) != nil {
			break
		}
	}
	return taskProjectionProof{}
}

// For pre-upgrade receipts a new time entry could change a task revision.
// Only accept a strict interval extension with the same task and graph.
// An edit, removal, new title or different graph needs current inference.
func intervalExtension(old, now taskProjectionProof, alias string) bool {
	a, ok := old.Tasks[alias]
	b, found := now.Tasks[alias]
	if !ok || !found || !portDigest(old.Graph) || old.Graph != now.Graph || a.URL == "" || a.URL != b.URL || !slices.Equal(a.Titles, b.Titles) || len(a.Intervals) >= len(b.Intervals) {
		return false
	}
	for _, v := range a.Intervals {
		if !slices.Contains(b.Intervals, v) {
			return false
		}
	}
	return true
}

type stableReplay struct {
	current      requestIndex
	tasks        taskProjectionProof
	byEvidence   map[string]string
	decisions    map[string]activitystore.ReconciliationCandidateSet
	conflicts    map[string]bool
	currentOwner map[string]bool
	rejected     map[string]map[string]bool
}

func (p *attributionRunPublication) newReplay(ctx context.Context, prepared AttributionRunPrepared) *stableReplay {
	if operation != nil && operation.Direct || !p.automatic || (p.input.AlgorithmVersion != generalLexicalAlgorithmVersion && p.input.AlgorithmVersion != activePolicy) || p.model == "synthetic-test" {
		return nil
	}
	current, err := readRequestIndex(ctx, prepared.Workspace)
	if err != nil {
		return nil
	}
	r := &stableReplay{current: current, tasks: readTaskProof(prepared.Workspace), byEvidence: map[string]string{}, decisions: map[string]activitystore.ReconciliationCandidateSet{}, conflicts: map[string]bool{}, currentOwner: map[string]bool{}, rejected: map[string]map[string]bool{}}
	for alias, ev := range p.input.Evidence {
		r.byEvidence[ev.ID] = alias
	}
	var trace struct {
		Deterministic []struct {
			Alias string `json:"activity_alias"`
		}
	}
	if json.Unmarshal(p.input.Trace, &trace) != nil {
		return nil
	}
	for _, v := range trace.Deterministic {
		r.conflicts[v.Alias] = true
	}
	return r
}

// v7 changes direct admission only. A new deterministic result blocks
// retention via conflicts. Never infer compatibility for future policies.
func directivePredecessor(current, prior string) bool {
	return current == "general-lexical-v7" && prior == "general-lexical-v6"
}

func keepPublishedDirectiveOwner(want, got activitystore.ReconciliationDecision) bool {
	return got.ID != "" && got.Category == "semantic" && got.InvocationID == want.InvocationID &&
		got.Outcome == want.Outcome && slices.Equal(got.Links, want.Links)
}

func (r *stableReplay) consider(ctx context.Context, p *attributionRunPublication, ix incrementalIndex, cases []attributionprovider.BatchCase, proofs map[prefixProof]bool, budget *int64, keys map[string]string) (verifiedHermes map[string]bool) {
	if r == nil {
		return
	}
	var prior requestIndex
	var catalog taskProjectionProof
	for _, c := range cases {
		entry := ix.Entries[c.ID]
		decision := entry.Decision
		alias := r.byEvidence[entry.EvidenceID]
		ev, ok := p.input.Evidence[alias]
		if !ok || ev.SourceID != entry.SourceID || alias == "" || r.conflicts[alias] || ev.Cursor.Status != "complete" {
			continue
		}
		if prior == nil {
			var err error
			prior, err = readRequestIndex(ctx, ix.Workspace)
			if err != nil {
				return
			}
			catalog = readTaskProof(ix.Workspace)
		}
		if !sameNativeRequest(prior, r.current, c.ID, alias) {
			continue
		}
		switch r.current[alias].Agent {
		case "codex":
			if entry.SourceIdentity == "" || entry.SourceIdentity != ev.Cursor.SourceIdentity || entry.SourceSize <= 0 || entry.SourceSize > ev.Cursor.Offset || !(prefixProof{entry.SourcePath, entry.SourceSize, entry.SourceSHA}).verify(proofs, budget) {
				continue
			}
		case "hermes":
			if p.live == nil || entry.SourcePath != p.selection.HermesState {
				continue
			}
			// A live SQLite cursor identifies a time window. Its boundary
			// rolls at midnight, even for an identical native instruction.
			// Bind reuse to this receipt and its exact projected case only.
			if alias == c.ID && entry.Key != "" && entry.Key == keys[alias] {
				if verifiedHermes == nil {
					verifiedHermes = map[string]bool{}
				}
				verifiedHermes[alias] = true
			}
		default:
			continue
		}
		key := activitystore.ReconciliationCandidateSet{ScopeID: p.input.ScopeID, ScopeRevision: p.input.ScopeRevision, ModelID: p.model, PromptVersion: p.input.PromptVersion, AlgorithmVersion: p.input.AlgorithmVersion, SourceID: ev.SourceID, SourceCursor: ev.Cursor, EvidenceID: ev.ID, ContextID: ix.Batch.ContextID}
		predecessor := directivePredecessor(key.AlgorithmVersion, ix.Policy)
		// A completed Codex request can outlive its materialized decision:
		// the append trigger can drop a stale cursor before reassessment.
		// Retain only the original owner with the verified source prefix,
		// identical instruction/dependencies and current task revisions.
		recoverPrefix := predecessor && r.current[alias].Agent == "codex" && entry.SourceSize < ev.Cursor.Offset && len(decision.SelectedTaskIDs) > 0
		if predecessor && !recoverPrefix {
			// Only a still-live original publication may be retained. Never
			// replace a v7 decision, including a retirement. A negative case
			// additionally requires the exact same current options and input.
			cur, present := p.publications[ev.ID]
			if !present || cur.ExpectedVersion != 0 || keys[alias] == "" || len(decision.SelectedTaskIDs) == 0 && entry.Key != keys[alias] {
				continue
			}
		}
		if recoverPrefix {
			ver, err := p.store.ReconciliationCandidateSetVersion(ctx, key)
			if err != nil {
				continue
			}
			if ver > 0 {
				// A newer linked publication, retirement or manual decision
				// takes precedence. Unrelated evidence rejects only tasks
				// actually offered, checked again in superseded below.
				if _, _, ok := p.store.ReplayOwner(ctx, key); !ok {
					continue
				}
			}
		}
		if predecessor {
			key.AlgorithmVersion = ix.Policy
		}
		version, owner, valid := p.store.ReplayOwner(ctx, key)
		if predecessor && owner != ix.Batch.ContextID {
			continue
		}
		if !valid {
			continue
		}
		key.ExpectedVersion = version
		// Abstentions are reusable for the exact case via incrementalReuse. An
		// unrelated shortlist is not a rejection of an unoffered historical link.
		if !predecessor && len(decision.SelectedTaskIDs) == 0 {
			// A current, explicit unrelated verdict for a task is contrary
			// evidence. Insufficient context is not a negative assertion.
			if owner == key.ContextID && decision.ReasonCode == "unrelated" {
				r.rejected[alias] = map[string]bool{}
				for _, id := range c.TaskOptions {
					r.rejected[alias][p.input.Tasks[id].TaskID] = true
				}
			}
			continue
		}
		ids := slices.Clone(c.TaskOptions)
		sort.Strings(ids)
		key.CandidateSetID = p.store.ScopedID("port-set-v4", key.ContextID, c.ID, strings.Join(ids, "\x00"))
		for _, id := range ids {
			task, found := p.input.Tasks[id]
			if !found || entry.TaskRevisions[id] != task.Revision && (ix.SemanticRevision || entry.TaskRevisions[id]+1 != task.Revision || !intervalExtension(catalog, r.tasks, id)) {
				valid = false
				break
			}
			row := activitystore.ReconciliationDecision{ContextID: key.ContextID, CandidateSetID: key.CandidateSetID, SourceID: ev.SourceID, SourceCursor: ev.Cursor, EvidenceID: ev.ID, TaskID: task.TaskID, TaskRevision: task.Revision, CandidateID: p.store.ScopedID("port-candidate-v4", ev.ID, task.TaskID), ModelID: p.model, AlgorithmVersion: key.AlgorithmVersion, PromptVersion: key.PromptVersion, ScopeID: key.ScopeID, ScopeRevision: key.ScopeRevision, InvocationID: ix.Batch.ID, Category: "semantic", Outcome: "abstained", OverrideContextID: p.store.ScopedID("port-override-v4", key.ScopeID, ev.ID)}
			if slices.Contains(decision.SelectedTaskIDs, id) {
				row.Links = []string{task.TaskID}
				row.Outcome = "linked"
			}
			row.ID = p.store.ScopedID("port-decision-v4", row.ContextID, row.TaskID, row.CandidateSetID, strconv.FormatInt(row.TaskRevision, 10), strconv.FormatInt(row.ScopeRevision, 10), ev.Cursor.Fingerprint, row.Outcome, strings.Join(row.Links, "\x00"), row.InvocationID)
			if predecessor && !recoverPrefix {
				// Exact read-back checks the current complete source cursor,
				// authorized scope, task revisions and every linked task.
				stored, ok, err := p.store.ReconciliationDecision(ctx, row)
				if err != nil || !ok || !keepPublishedDirectiveOwner(row, stored) {
					valid = false
					break
				}
				row.ID = stored.ID
			}
			key.Decisions = append(key.Decisions, row)
		}
		if !valid {
			continue
		}
		priorSet, exists := r.decisions[alias]
		if exists && !r.currentOwner[alias] && owner != key.ContextID && !slices.Equal(replayTargets(priorSet), replayTargets(key)) {
			r.conflicts[alias] = true
			continue
		}
		if !exists || owner == key.ContextID || !r.currentOwner[alias] && key.ContextID < priorSet.ContextID {
			r.decisions[alias] = key
			r.currentOwner[alias] = owner == key.ContextID
		}
	}
	return
}
func replayTargets(k activitystore.ReconciliationCandidateSet) []string {
	var a []string
	for _, d := range k.Decisions {
		a = append(a, d.Links...)
	}
	sort.Strings(a)
	return a
}

func (r *stableReplay) superseded(alias string, key activitystore.ReconciliationCandidateSet) bool {
	for _, task := range replayTargets(key) {
		if r.rejected[alias][task] {
			return true
		}
	}
	return false
}

func sameRetrievalPolicy(current, prior string) bool {
	return current == prior || prior == "" && current == portAlgorithmVersion
}

// Retrieval versions can change without changing a single provider byte.
// Only reuse a fully identical negative request after an upgrade. Positive
// decisions or changed options always stay within their own policy.
func exactPriorAbstention(current, wireSHA string, ix incrementalIndex) bool {
	const family = "general-lexical-v"
	version := func(s string) int {
		suffix, ok := strings.CutPrefix(s, family)
		if !ok {
			return 0
		}
		n, err := strconv.Atoi(suffix)
		if err != nil || n < 1 || strconv.Itoa(n) != suffix {
			return 0
		}
		return n
	}
	previous := version(ix.Policy)
	if previous == 0 || previous >= version(current) || current != generalLexicalAlgorithmVersion || !portDigest(wireSHA) || ix.WireSHA != wireSHA || len(ix.Entries) == 0 {
		return false
	}
	for _, v := range ix.Entries {
		if len(v.Decision.SelectedTaskIDs) != 0 || v.Decision.ReasonCode != "insufficient" {
			return false
		}
	}
	return true
}

func (r *stableReplay) priorAbstentionOwner(ctx context.Context, p *attributionRunPublication, ix incrementalIndex) bool {
	if r == nil {
		return false
	}
	old, err := readRequestIndex(ctx, ix.Workspace)
	if err != nil {
		return false
	}
	for alias, v := range ix.Entries {
		key, ok := p.publications[v.EvidenceID]
		if !ok || r.conflicts[alias] || r.byEvidence[v.EvidenceID] != alias || r.current[alias].Agent != "codex" || !sameNativeRequest(old, r.current, alias, alias) {
			return false
		}
		if key.ExpectedVersion > 0 {
			if _, owner, valid := p.store.ReplayOwner(ctx, key); !valid || owner != ix.Batch.ContextID {
				return false
			}
		}
		key.AlgorithmVersion = ix.Policy
		if _, owner, valid := p.store.ReplayOwner(ctx, key); !valid || owner != ix.Batch.ContextID {
			return false
		}
	}
	return true
}
