package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
)

const activePolicy = "active-context-g-v2"

// Optional local veto. Include its digest in preparation and progress,
// never the private expression itself.
func activeVeto() string { return os.Getenv("CLOCKOLI_ACTIVE_EXCLUDE") }
func activeScope() string {
	if automaticAlgorithm() != activePolicy {
		return generalLexicalAlgorithmVersion
	}
	sum := sha256.Sum256([]byte(activeVeto()))
	return activePolicy + "-" + hex.EncodeToString(sum[:])
}
func automaticAlgorithm() string {
	if os.Getenv("CLOCKOLI_ATTRIBUTION_STRATEGY") == "G" {
		return activePolicy
	}
	return generalLexicalAlgorithmVersion
}

// Only a sealed, high confidence single choice that is still linked in the
// current scope can seed retrieval. A proposal or stale cache file cannot.
func priorTaskContext(ctx context.Context, s *activitystore.Store, c AttributionRunPreparation, snap clockolitime.AttributionSnapshot, inventory map[string]attributionsource.Entry) attributionparity.ContinuationContext {
	out := attributionparity.ContinuationContext{Tasks: map[string]string{}, Contextual: map[string]bool{}, Groups: map[string]string{}}
	if c.MatchingPolicy != attributionparity.GeneralLexicalPolicy {
		return out
	}
	out.Active = automaticAlgorithm() == activePolicy
	if out.Active {
		out.Veto = activeVeto()
	}
	if c.sealed != nil && operation != nil && c.StorageLogin != "" {
		out.DirectOnly = operation.Direct
		out.Actions = map[string]string{}
		out.ConfirmRun = githubRunLookup(ctx, c.StorageLogin, c.Destination)
	}
	scope := s.ScopedID("clockoli-time-scope", c.Destination, c.StorageLogin, c.ActorKind, c.ActorID)
	tasks := map[string]string{}
	for _, r := range snap.CatalogRecords() {
		tasks[runPreparationTaskAlias(r.URL)] = s.ScopedID("clockoli-time-task", scope, r.TaskKind, r.TaskID)
	}
	paths := map[string]string{}
	var live attributionsource.HermesInputs
	if c.HermesLive {
		var e error
		live, e = attributionsource.ReadHermesInputs(ctx, c.HermesState, c.CohortStartUTC, c.CutoffUTC, inventory)
		if e != nil {
			return out
		}
	}
	for id, v := range inventory {
		switch v.Agent {
		case "codex":
			paths[v.SourcePath] = v.Agent
			out.Groups[id] = id
		case "hermes":
			if group := live.Continuity[v.NativeSessionID]; group != "" {
				out.Groups[id] = group
				paths[v.SourcePath] = v.Agent
			}
		}
	}
	if len(paths) == 0 {
		return out
	}
	root := filepath.Dir(c.Output)
	dir := incrementalIndexDir(root)
	if st, e := os.Lstat(dir); e != nil || !st.IsDir() || privatefs.Perm(dir, st)&0077 != 0 {
		return out
	}
	files, e := os.ReadDir(dir)
	if e != nil {
		return out
	}
	// An append creates another signed prefix of the same file. Read the
	// shared bytes once so filename order cannot crowd out recent anchors.
	type anchor struct {
		id, task   string
		contextual bool
		proof      prefixProof
	}
	var anchors []anchor
	pending := map[prefixProof]bool{}
	budget := int64(256 << 20)
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") || !f.Type().IsRegular() {
			continue
		}
		raw, e := runPrivateJSON(filepath.Join(dir, f.Name()))
		var ix incrementalIndex
		if e != nil || json.Unmarshal(raw, &ix) != nil || ix.ScopeID != scope || ix.DB != c.DB || ix.Prompt != portPromptVersion || ix.Model == "synthetic-test" || filepath.Dir(ix.Workspace) != root || filepath.Base(ix.Workspace)+".json" != f.Name() {
			continue
		}
		seal := ix.Seal
		ix.Seal = ""
		unsigned, e := json.Marshal(ix)
		if e != nil || !portDigest(seal) || subtle.ConstantTimeCompare([]byte(seal), []byte(s.ScopedID("incremental-index-v1", string(unsigned)))) != 1 {
			continue
		}
		prior, e := runPrivateJSON(filepath.Join(ix.Workspace, "port", "batch", "provider-wire-stdin.txt"))
		digest := sha256.Sum256(prior)
		if e != nil || ix.WireSHA != hex.EncodeToString(digest[:]) {
			continue
		}
		contextTasks := priorContextTasks(prior)
		for id, old := range ix.Entries {
			decision := old.Decision
			agent := paths[old.SourcePath]
			if agent == "" || decision.ID != id || decision.Confidence != "high" || len(decision.SelectedTaskIDs) != 1 {
				continue
			}
			task := decision.SelectedTaskIDs[0]
			if tasks[task] == "" || old.TaskRevisions[task] <= 0 {
				continue
			}
			if !s.VerifiedPredecessor(ctx, scope, old.SourceID, old.SourceIdentity, old.EvidenceID, tasks[task], ix.Batch.ID, old.TaskRevisions[task], agent == "codex") {
				continue
			}
			a := anchor{id: id, task: task, contextual: contextTasks[id] == task}
			if agent == "codex" {
				if old.SourceSize <= 0 || !portDigest(old.SourceSHA) {
					continue
				}
				a.proof = prefixProof{old.SourcePath, old.SourceSize, old.SourceSHA}
				pending[a.proof] = true
			}
			anchors = append(anchors, a)
		}
	}
	proofs := map[prefixProof]bool{}
	verifyPrefixes(pending, proofs, &budget)
	for _, a := range anchors {
		if a.proof.path == "" || proofs[a.proof] {
			out.Tasks[a.id] = a.task
			out.Contextual[a.id] = a.contextual
		}
	}
	return out
}

// Only read the provenance of a previous case from its authenticated wire.
// Reconstruct excerpts afresh from the current native projection.
func priorContextTasks(wire []byte) map[string]string {
	var data struct {
		Cases []struct {
			ID       string `json:"case_id"`
			Activity struct {
				Prior []struct {
					Parts []string `json:"redacted_context"`
				} `json:"preceding_user_context"`
			}
		}
	}
	if !bytes.HasPrefix(wire, []byte(attributionprovider.BatchPreamble)) || json.Unmarshal(wire[len(attributionprovider.BatchPreamble):], &data) != nil {
		return nil
	}
	out := map[string]string{}
	for _, c := range data.Cases {
		if len(c.Activity.Prior) != 1 || len(c.Activity.Prior[0].Parts) != 1 {
			continue
		}
		if label, ok := strings.CutPrefix(c.Activity.Prior[0].Parts[0], "Prior linked task "); ok {
			if id, _, ok := strings.Cut(label, ": "); ok {
				out[c.ID] = id
			}
		}
	}
	return out
}
