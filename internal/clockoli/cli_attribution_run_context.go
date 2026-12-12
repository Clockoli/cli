package clockoli

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
)

// Only a sealed, high confidence single choice that is still linked in the
// current scope can seed retrieval. A proposal or stale cache file cannot.
func priorTaskContext(ctx context.Context, s *activitystore.Store, c AttributionRunPreparation, snap clockolitime.AttributionSnapshot, inventory map[string]attributionsource.Entry) attributionparity.ContinuationContext {
	out := attributionparity.ContinuationContext{Tasks: map[string]string{}, Groups: map[string]string{}}
	if c.MatchingPolicy != attributionparity.GeneralLexicalPolicy {
		return out
	}
	scope := s.ScopedID("clockoli-time-scope", c.Destination, c.StorageLogin, c.ActorKind, c.ActorID)
	tasks := map[string]string{}
	for _, r := range snap.Records {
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
	if st, e := os.Lstat(dir); e != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return out
	}
	files, e := os.ReadDir(dir)
	if e != nil {
		return out
	}
	prefixes := map[string]bool{}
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
			if agent == "codex" {
				k := old.SourcePath + "\x00" + old.SourceSHA
				if _, ok := prefixes[k]; !ok {
					if old.SourceSize <= 0 || old.SourceSize > budget {
						continue
					}
					budget -= old.SourceSize
					digest, err := hashSelectedExtent(ctx, old.SourcePath, old.SourceSize, false)
					prefixes[k] = err == nil && digest == old.SourceSHA
				}
				if !prefixes[k] {
					continue
				}
			}
			if s.VerifiedPredecessor(ctx, scope, old.SourceID, old.SourceIdentity, old.EvidenceID, tasks[task], ix.Batch.ID, old.TaskRevisions[task], agent == "codex") {
				out.Tasks[id] = task
			}
		}
	}
	return out
}
