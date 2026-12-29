package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Clockoli/cli/internal/privatefs"

	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionopencode"
	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/pkg/ai"
)

type incrementalEntry struct {
	Key, SourceID, EvidenceID             string
	SourcePath, SourceSHA, SourceIdentity string
	SourceSize                            int64
	TaskRevisions                         map[string]int64
	Decision                              attributionprovider.BatchDecision
}
type incrementalIndex struct {
	Workspace, WireSHA, ScopeID, Model, Prompt, DB, ProviderSource string
	Policy                                                         string `json:",omitempty"`
	SemanticRevision                                               bool   `json:",omitempty"`
	Entries                                                        map[string]incrementalEntry
	// The exact original invocation, including its measured usage and every
	// offered choice, is required before any entry may be reused.
	Batch activitystore.AttributionBatch
	Seal  string
}

func incrementalBatchMatches(p *attributionRunPublication, index incrementalIndex, cases []attributionprovider.BatchCase, stored activitystore.AttributionBatch) bool {
	if stored.ID != index.Batch.ID || stored.ContextID != index.Batch.ContextID || stored.ModelID != index.Model || stored.PromptVersion != index.Prompt || stored.InputTokens != index.Batch.InputTokens || stored.OutputTokens != index.Batch.OutputTokens || len(stored.Cases) != len(index.Entries) || len(index.Batch.Cases) != len(stored.Cases) {
		return false
	}
	byID := make(map[string]attributionprovider.BatchCase, len(cases))
	for _, c := range cases {
		byID[c.ID] = c
	}
	seen := map[string]bool{}
	for i, original := range index.Batch.Cases {
		actual := stored.Cases[i]
		if actual.ID != original.ID || len(actual.Offers) != len(original.Offers) {
			return false
		}
		var c attributionprovider.BatchCase
		var entry incrementalEntry
		found := false
		for id, item := range index.Entries {
			if p.store.ScopedID("python-port-case-v4", id) == original.ID {
				c, found = byID[id]
				entry = item
				if seen[id] {
					return false
				}
				seen[id] = true
				break
			}
		}
		if !found || len(c.TaskOptions) != len(actual.Offers) {
			return false
		}
		selected := map[string]bool{}
		for _, alias := range entry.Decision.SelectedTaskIDs {
			selected[alias] = true
		}
		for j, alias := range c.TaskOptions {
			task, ok := p.input.Tasks[alias]
			// An unrelated retired task in another case does not invalidate
			// the original receipt. Reuse below still requires the complete
			// current scope and every task of the individual case.
			if !ok {
				task.TaskID = original.Offers[j].TaskID
			}
			if actual.Offers[j].TaskID != task.TaskID || actual.Offers[j].TaskRevision != entry.TaskRevisions[alias] || actual.Offers[j].TaskID != original.Offers[j].TaskID || actual.Offers[j].TaskRevision != original.Offers[j].TaskRevision || actual.Offers[j].ChoiceID != original.Offers[j].ChoiceID {
				return false
			}
			choice := p.store.ScopedID("python-port-abstain-v4", stored.ContextID, actual.ID, task.TaskID)
			if selected[alias] {
				choice = task.TaskID
			}
			if actual.Offers[j].ChoiceID != choice {
				return false
			}
		}
	}
	return len(seen) == len(index.Entries)
}

func incrementalIndexDir(root string) string { return filepath.Join(root, ".incremental-index-v1") }

func incrementalPrivateDir(path string) error {
	if err := privatefs.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || privatefs.Perm(path, info)&0077 != 0 {
		return errors.New("unsafe incremental cache directory")
	}
	return nil
}

func incrementalSource(p *attributionRunPublication, inventory map[string]attributionsource.Entry, hermes, sourceID string) (string, int64, string, error) {
	if p.generic != nil {
		src, ok := p.generic.sources[sourceID]
		if !ok {
			return "", 0, "", activitystore.ErrConflict
		}
		return src.Path, src.Cursor.SourceSize, src.Cursor.Fingerprint, nil
	}
	for _, e := range inventory {
		path, typ := e.SourcePath, "jsonl"
		if e.Agent == "hermes" {
			path, typ = hermes, "sqlite"
		} else if e.Agent == "opencode" {
			typ = "sqlite"
		}
		id, err := p.store.SourceID(e.Agent, typ, path)
		if err != nil {
			return "", 0, "", err
		}
		if id != sourceID {
			continue
		}
		if e.Agent == "opencode" {
			snapshot, snapshotErr := attributionopencode.ReadWindow(context.Background(), path, p.selection.CohortStartUTC, p.selection.CutoffUTC)
			if snapshotErr != nil || !snapshot.Sessions[e.NativeSessionID] {
				return "", 0, "", errors.New("OpenCode source unavailable")
			}
			return path, snapshot.Cursor.SourceSize, snapshot.Fingerprint, nil
		}
		if typ == "jsonl" {
			digest, err := selectedJSONLCursorDigest(context.Background(), p.store, id, path)
			if err != nil {
				return "", 0, "", err
			}
			cursor, found, err := p.store.Cursor(context.Background(), id)
			if err != nil || !found || cursor.Fingerprint != digest {
				return "", 0, "", errors.New("selected JSONL cursor changed")
			}
			return path, cursor.SourceSize, digest, nil
		}
		if p.live != nil && e.Agent == "hermes" {
			cursor, exists, err := p.store.Cursor(context.Background(), id)
			if err != nil || !exists || cursor.Status != "complete" {
				return "", 0, "", errors.New("Hermes evidence missing")
			}
			return path, cursor.SourceSize, p.live.Digest, nil
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return "", 0, "", errors.New("source unavailable")
		}
		digest, err := runPreparationHash(path)
		return path, info.Size(), digest, err
	}
	return "", 0, "", errors.New("source mapping unavailable")
}

// Append-only reuse is optional. Bound the per-candidate prefix proof, not
// the supported source size: larger appends simply run normal inference.
const incrementalPrefixMaxBytes int64 = 64 << 20

// Cases from the same transcript usually share one sealed file revision.
// Verify it once within the current run. No cross-invocation stat cache.
type prefixProof struct {
	path string
	size int64
	hash string
}

func (k prefixProof) verify(proofs map[prefixProof]bool, budget *int64) bool {
	if ok, found := proofs[k]; found {
		return ok
	}
	ok := incrementalPrefixBudget(k.path, k.size, k.hash, budget)
	if proofs != nil {
		proofs[k] = ok
	}
	return ok
}

// Authenticate only the exact SHA of each signed prefix. A proof for a
// larger prefix never implicitly validates an earlier one.
func verifyPrefixes(pending, proofs map[prefixProof]bool, remaining *int64) {
	groups := map[string][]prefixProof{}
	for k := range pending {
		groups[k.path] = append(groups[k.path], k)
	}
	paths := make([]string, 0, len(groups))
	for path := range groups {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		group := groups[path]
		sort.Slice(group, func(i, j int) bool { return group[i].size < group[j].size })
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
			f.Close()
			continue
		}
		h := sha256.New()
		var offset int64
		for _, k := range group {
			n := k.size - offset
			if k.size <= 0 || n > *remaining && ai.IndexedCodex(f, false) == nil {
				break
			}
			*remaining = max(0, *remaining-n)
			if _, err := io.CopyN(h, f, n); err != nil {
				break
			}
			proofs[k] = hex.EncodeToString(h.Sum(nil)) == k.hash
			offset = k.size
		}
		f.Close()
	}
}

func incrementalPrefix(path string, size int64, want string) bool {
	remaining := incrementalPrefixMaxBytes
	return incrementalPrefixBudget(path, size, want, &remaining)
}

func incrementalPrefixBudget(path string, size int64, want string, remaining *int64) bool {
	if remaining == nil || size < 0 || size > *remaining || !portDigest(want) {
		return false
	}
	*remaining -= size
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < size {
		return false
	}
	h := sha256.New()
	n, err := io.CopyN(h, f, size)
	return err == nil && n == size && hex.EncodeToString(h.Sum(nil)) == want
}

func incrementalSourceContentStable(path string, entry incrementalEntry, cursor activitystore.CursorState, size int64, sqlite bool) bool {
	remaining := incrementalPrefixMaxBytes
	return incrementalSourceContentStableBudget(path, entry, cursor, size, sqlite, &remaining, nil)
}

func incrementalSourceContentStableBudget(path string, entry incrementalEntry, cursor activitystore.CursorState, size int64, sqlite bool, remaining *int64, proofs map[prefixProof]bool) bool {
	if cursor.Status != "complete" || cursor.SourceSize != size || cursor.SourceIdentity == "" || entry.SourceIdentity != cursor.SourceIdentity || !portDigest(entry.SourceSHA) {
		return false
	}
	if cursor.Offset == 0 {
		// OpenCode SQLite has no append-only byte cursor. Its bounded pinned
		// content fingerprint is checked against the old and new index entries.
		return entry.SourceSize == size
	}
	if cursor.Offset != cursor.SourceSize {
		return false
	}
	if sqlite {
		// SQLite page rewrites are not append-only. The exact case key and
		// evidence ID, plus the newly mapped complete cursor and source hash,
		// bind the same decision input without assuming byte-prefix stability.
		return ai.CheckHermesSourceSealed(path) == nil
	}
	return (prefixProof{path, entry.SourceSize, entry.SourceSHA}).verify(proofs, remaining)
}

// An owner-private decision index is written only after the store transaction
// and exact publication succeed. A prior seal and original wire must still
// validate at reuse time. A changed source prefix cannot be treated as append.
func incrementalSave(root string, p *attributionRunPublication, prepared AttributionRunPrepared, wire []byte, inventory map[string]attributionsource.Entry, hermes string, results []attributionprovider.BatchDecision) error {
	if len(results) == 0 || len(p.query.Cases) == 0 {
		return nil
	}
	keys, err := incrementalCaseKeys(wire)
	if err != nil {
		return err
	}
	index := incrementalIndex{SemanticRevision: true, Workspace: prepared.Workspace, ScopeID: p.input.ScopeID, Model: p.model, Prompt: portPromptVersion, Policy: p.input.AlgorithmVersion, DB: prepared.DB, ProviderSource: p.providerSource, Entries: map[string]incrementalEntry{}}
	stored, ok, err := p.store.ReadAttributionBatch(context.Background(), p.query)
	if err != nil || !ok {
		return errors.New("original incremental invocation unavailable")
	}
	index.Batch = stored
	h := sha256.Sum256(wire)
	index.WireSHA = hex.EncodeToString(h[:])
	for _, d := range results {
		if _, reused := p.reused[d.ID]; reused {
			continue // Its original invocation belongs to an earlier sealed index.
		}
		ev, ok := p.input.Evidence[d.ID]
		if !ok {
			return errors.New("index evidence unavailable")
		}
		path, size, digest, err := incrementalSource(p, inventory, hermes, ev.SourceID)
		if err != nil {
			return err
		}
		if p.sourceHashes[ev.SourceID] != digest || ev.Cursor.SourceSize != size {
			return errors.New("source changed after exact preparation")
		}
		var options []string
		for _, c := range p.fullCases {
			if c.ID == d.ID {
				options = c.TaskOptions
				break
			}
		}
		if len(options) == 0 {
			return errors.New("index options unavailable")
		}
		revs := map[string]int64{}
		for _, alias := range options {
			revs[alias] = p.input.Tasks[alias].Revision
		}
		index.Entries[d.ID] = incrementalEntry{Key: keys[d.ID], SourceID: ev.SourceID, EvidenceID: ev.ID, SourcePath: path, SourceSHA: digest, SourceIdentity: ev.Cursor.SourceIdentity, SourceSize: size, TaskRevisions: revs, Decision: d}
	}
	oldCases, err := attributionprovider.ValidateBatchWire(wire)
	if err != nil || !incrementalBatchMatches(p, index, oldCases, stored) {
		return errors.New("incremental index differs from durable invocation")
	}
	dir := incrementalIndexDir(root)
	if err := incrementalPrivateDir(dir); err != nil {
		return err
	}
	unsigned, err := json.Marshal(index)
	if err != nil {
		return err
	}
	index.Seal = p.store.ScopedID("incremental-index-v1", string(unsigned))
	data, err := json.Marshal(index)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, filepath.Base(prepared.Workspace)+".json")
	if _, err := os.Lstat(path); err == nil {
		previous, err := runPrivateJSON(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(previous, data) {
			// Durable batch choices survive a missing private response, but its
			// confidence/reason do not. Keep the already sealed original metadata
			// when an exact categorical recovery republishes the same workspace.
			var prior incrementalIndex
			if json.Unmarshal(previous, &prior) == nil {
				seal := prior.Seal
				prior.Seal = ""
				original, e := json.Marshal(prior)
				if e == nil && portDigest(seal) && subtle.ConstantTimeCompare([]byte(seal), []byte(p.store.ScopedID("incremental-index-v1", string(original)))) == 1 && len(prior.Entries) == len(index.Entries) {
					valid := true
					for id, old := range prior.Entries {
						current, ok := index.Entries[id]
						if !ok || old.Decision.ID != current.Decision.ID || len(old.Decision.SelectedTaskIDs) != len(current.Decision.SelectedTaskIDs) {
							valid = false
							break
						}
						for i, selected := range old.Decision.SelectedTaskIDs {
							if selected != current.Decision.SelectedTaskIDs[i] {
								valid = false
								break
							}
						}
						if !valid {
							break
						}
						old.Decision.Confidence = current.Decision.Confidence
						old.Decision.ReasonCode = current.Decision.ReasonCode
						prior.Entries[id] = old
					}
					if valid {
						// Retain the original signed format on an exact legacy recovery.
						prior.SemanticRevision = index.SemanticRevision
						adjusted, e := json.Marshal(prior)
						if e == nil && bytes.Equal(adjusted, unsigned) {
							return nil
						}
					}
				}
			}
			return errors.New("incremental index conflict")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func incrementalReuse(root string, p *attributionRunPublication, prepared AttributionRunPrepared, wire []byte, inventory map[string]attributionsource.Entry, hermes string) (map[string]attributionprovider.BatchDecision, error) {
	var keys map[string]string
	var err error
	if len(p.fullCases) != 0 {
		keys, err = incrementalCaseKeys(wire)
		if err != nil {
			return nil, err
		}
	}
	result := map[string]attributionprovider.BatchDecision{}
	batches := map[string]activitystore.AttributionBatch{}
	picked := map[string]string{} // Preserve ReadDir's former filename-order preference.
	replay := p.newReplay(context.Background(), prepared)
	prefixBudget := 2 * incrementalPrefixMaxBytes
	proofs := map[prefixProof]bool{}
	hermesID := ""
	if hermes != "" {
		hermesID, err = p.store.SourceID("hermes", "sqlite", hermes)
		if err != nil {
			return nil, err
		}
	}
	dir := incrementalIndexDir(root)
	if info, e := os.Lstat(dir); e == nil {
		if !info.IsDir() || privatefs.Perm(dir, info)&0077 != 0 {
			return nil, errors.New("unsafe incremental cache directory")
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	stream, err := os.Open(dir)
	if os.IsNotExist(err) {
		p.reusedBatch = batches
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	currentWire := sha256.Sum256(wire)
	wireSHA := hex.EncodeToString(currentWire[:])
	loadIndex := func(file os.DirEntry) (incrementalIndex, bool) {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".json") {
			return incrementalIndex{}, false
		}
		raw, err := runPrivateJSON(filepath.Join(dir, file.Name()))
		if err != nil {
			return incrementalIndex{}, false
		}
		var old incrementalIndex
		if json.Unmarshal(raw, &old) != nil || old.ScopeID != p.input.ScopeID || old.Model != p.model || old.Prompt != portPromptVersion || !(sameRetrievalPolicy(p.input.AlgorithmVersion, old.Policy) || replay != nil && (directivePredecessor(p.input.AlgorithmVersion, old.Policy) || exactPriorAbstention(p.input.AlgorithmVersion, wireSHA, old))) || old.DB != prepared.DB || old.ProviderSource != p.providerSource || old.Workspace == prepared.Workspace || filepath.Dir(old.Workspace) != root || filepath.Base(old.Workspace)+".json" != file.Name() {
			return incrementalIndex{}, false
		}
		signature := old.Seal
		old.Seal = ""
		unsigned, err := json.Marshal(old)
		if err != nil || !portDigest(signature) || subtle.ConstantTimeCompare([]byte(signature), []byte(p.store.ScopedID("incremental-index-v1", string(unsigned)))) != 1 {
			return incrementalIndex{}, false
		}

		return old, true
	}
	// One transcript may have many authenticated historical sizes. Check them
	// together so unrelated appends cannot spend the byte budget repeatedly.
	if replay != nil {
		paths := map[string]bool{}
		for _, e := range inventory {
			if e.Agent == "codex" {
				paths[e.SourcePath] = true
			}
		}
		if len(paths) > 0 {
			pending := map[prefixProof]bool{}
			for len(pending) < 8192 {
				page, e := stream.ReadDir(128)
				if e != nil && !errors.Is(e, io.EOF) {
					return nil, e
				}
				for _, file := range page {
					index, ok := loadIndex(file)
					if !ok {
						continue
					}
					for _, v := range index.Entries {
						if len(pending) >= 8192 {
							break
						}
						alias := replay.byEvidence[v.EvidenceID]
						ev, found := p.input.Evidence[alias]
						if found && ev.SourceID == v.SourceID && v.SourceIdentity != "" && v.SourceIdentity == ev.Cursor.SourceIdentity && paths[v.SourcePath] && v.SourceSize > 0 && v.SourceSize <= ev.Cursor.Offset && portDigest(v.SourceSHA) {
							pending[prefixProof{v.SourcePath, v.SourceSize, v.SourceSHA}] = true
						}
					}
				}
				if errors.Is(e, io.EOF) {
					break
				}
			}
			if _, e := stream.Seek(0, io.SeekStart); e != nil {
				return nil, e
			}
			verifyPrefixes(pending, proofs, &prefixBudget)
		}
	}

	// Scan historical indexes in bounded pages. Never delete sealed workspaces
	// or pending batches to satisfy an arbitrary index count; all recoverable
	// decisions remain eligible even when the directory grows past 1024.
	for {
		files, readErr := stream.ReadDir(128)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		for _, file := range files {
			old, ok := loadIndex(file)
			if !ok {
				continue
			}
			if info, err := os.Lstat(old.Workspace); err != nil || !info.IsDir() || privatefs.Perm(old.Workspace, info)&0077 != 0 {
				continue
			}
			seal, err := runPrivateJSON(filepath.Join(old.Workspace, "complete.json"))
			if err != nil {
				continue
			}
			var complete runPreparationSeal
			if json.Unmarshal(seal, &complete) != nil || len(complete.Artifacts) < 3 {
				continue
			}
			artifacts, err := runPreparationArtifacts(old.Workspace)
			if err != nil || len(artifacts) != len(complete.Artifacts) {
				continue
			}
			valid := true
			for k, v := range complete.Artifacts {
				if artifacts[k] != v {
					valid = false
					break
				}
			}
			if !valid {
				continue
			}
			priorWire, err := runPrivateJSON(filepath.Join(old.Workspace, "port", "batch", "provider-wire-stdin.txt"))
			if err != nil {
				continue
			}
			h := sha256.Sum256(priorWire)
			if old.WireSHA != hex.EncodeToString(h[:]) {
				continue
			}
			oldKeys, err := incrementalCaseKeys(priorWire)
			if err != nil {
				continue
			}
			oldCases, err := attributionprovider.ValidateBatchWire(priorWire)
			if err != nil {
				continue
			}
			oldResults := make([]attributionprovider.BatchDecision, 0, len(old.Entries))
			indexedCases := make([]attributionprovider.BatchCase, 0, len(old.Entries))
			for _, c := range oldCases {
				entry, ok := old.Entries[c.ID]
				if !ok {
					continue
				}
				if entry.Key != oldKeys[c.ID] {
					valid = false
					break
				}
				indexedCases = append(indexedCases, c)
				oldResults = append(oldResults, entry.Decision)
			}
			if !valid || len(indexedCases) != len(old.Entries) || len(indexedCases) == 0 {
				continue
			}
			body, _ := json.Marshal(struct {
				Results []attributionprovider.BatchDecision `json:"results"`
			}{oldResults})
			if _, err = attributionprovider.DecodeBatchResponse(body, indexedCases); err != nil {
				continue
			}
			// ReadAttributionBatch checks usage plus the complete invocation outbox
			// atomically. A sealed file alone cannot survive a rolled-back store.
			query := old.Batch
			query.Cases = append([]activitystore.AttributionBatchCase(nil), old.Batch.Cases...)
			for i := range query.Cases {
				query.Cases[i].Offers = append([]activitystore.AttributionBatchOffer(nil), query.Cases[i].Offers...)
				for j := range query.Cases[i].Offers {
					query.Cases[i].Offers[j].ChoiceID = ""
				}
			}
			stored, exists, err := p.store.ReadOriginalInvocation(context.Background(), query)
			if err != nil || !exists || !incrementalBatchMatches(p, old, indexedCases, stored) {
				continue
			}
			var verifiedHermes map[string]bool
			legacy := !sameRetrievalPolicy(p.input.AlgorithmVersion, old.Policy)
			if legacy && directivePredecessor(p.input.AlgorithmVersion, old.Policy) {
				// Keep the existing publication under its original policy.
				// Do not translate an old paid result into a new decision.
				replay.consider(context.Background(), p, old, indexedCases, proofs, &prefixBudget, keys)
				continue
			}
			if legacy {
				if !bytes.Equal(priorWire, wire) || !replay.priorAbstentionOwner(context.Background(), p, old) {
					continue
				}
			} else {
				verifiedHermes = replay.consider(context.Background(), p, old, indexedCases, proofs, &prefixBudget, keys)
			}
			for _, c := range p.fullCases {
				if prior, ok := picked[c.ID]; ok && file.Name() >= prior {
					continue
				}
				entry, ok := old.Entries[c.ID]
				if !ok || entry.Key != keys[c.ID] {
					continue
				}
				ev := p.input.Evidence[c.ID]
				if ev.ID != entry.EvidenceID || ev.SourceID != entry.SourceID || len(entry.TaskRevisions) != len(c.TaskOptions) {
					continue
				}
				path, size, digest, err := incrementalSource(p, inventory, hermes, ev.SourceID)
				if err != nil || size != ev.Cursor.SourceSize || digest != p.sourceHashes[ev.SourceID] || path != entry.SourcePath {
					continue
				}
				if p.generic != nil {
					if ev.Cursor.SourceIdentity != entry.SourceIdentity || digest != entry.SourceSHA && (filepath.Ext(path) != ".jsonl" || !incrementalSourceContentStableBudget(path, entry, ev.Cursor, size, false, &prefixBudget, proofs)) {
						continue
					}
				} else if ev.SourceID == hermesID && p.live != nil {
					if !verifiedHermes[c.ID] && (replay != nil || ev.Cursor.SourceIdentity != entry.SourceIdentity) {
						continue
					}
				} else if ev.Cursor.Offset == 0 && digest != entry.SourceSHA || !incrementalSourceContentStableBudget(path, entry, ev.Cursor, size, ev.SourceID == hermesID, &prefixBudget, proofs) {
					continue
				}
				match := true
				for _, alias := range c.TaskOptions {
					if entry.TaskRevisions[alias] != p.input.Tasks[alias].Revision {
						match = false
						break
					}
				}
				if match {
					result[c.ID] = entry.Decision
					batches[c.ID] = old.Batch
					picked[c.ID] = file.Name()
					if legacy {
						if p.priorPolicy == nil {
							p.priorPolicy = map[string]bool{}
						}
						p.priorPolicy[c.ID] = true
					} else {
						delete(p.priorPolicy, c.ID)
					}
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	if replay != nil {
		for alias, key := range replay.decisions {
			if replay.conflicts[alias] || replay.superseded(alias, key) {
				continue
			}
			if len(p.retained) == 0 {
				p.retained = map[string]activitystore.ReconciliationCandidateSet{}
			}
			p.retained[alias] = key
			delete(result, alias)
			delete(batches, alias)
		}
	}
	p.reusedBatch = batches
	return result, nil
}

// Retain the port's exact instruction, catalog and relationship context; only
// remove the cases already validated against the same decision inputs.
func incrementalWire(wire []byte, fresh map[string]bool) ([]byte, error) {
	var body struct {
		Version int `json:"version"`

		Instruction       string            `json:"instruction"`
		TaskCatalog       json.RawMessage   `json:"task_catalog"`
		TaskRelationships json.RawMessage   `json:"task_relationships"`
		Cases             []json.RawMessage `json:"cases"`
	}
	if err := json.Unmarshal(wire[len(attributionprovider.BatchPreamble):], &body); err != nil {
		return nil, err
	}
	chosen := []json.RawMessage{}
	for _, raw := range body.Cases {
		var item struct {
			ID string `json:"case_id"`
		}
		if json.Unmarshal(raw, &item) != nil {
			return nil, errors.New("invalid case")
		}
		if fresh[item.ID] {
			chosen = append(chosen, raw)
		}
	}
	if generalProjectedCatalog(body.TaskCatalog) {
		var full map[string]any
		if err := json.Unmarshal(wire[len(attributionprovider.BatchPreamble):], &full); err != nil {
			return nil, err
		}
		selected := []any{}
		for _, item := range chosen {
			var decoded any
			if err := json.Unmarshal(item, &decoded); err != nil {
				return nil, err
			}
			selected = append(selected, decoded)
		}
		full["cases"] = selected
		minimal, err := generalProviderProjection(full)
		if err != nil {
			return nil, err
		}
		result, err := attributionparity.SerializeBatch([]byte(attributionprovider.BatchPreamble), minimal)
		if err != nil {
			return nil, err
		}
		if _, err := attributionprovider.ValidateBatchWire(result); err != nil {
			return nil, err
		}
		return result, nil
	}
	partial, err := json.Marshal(struct {
		Version           int               `json:"version"`
		Instruction       string            `json:"instruction"`
		TaskCatalog       json.RawMessage   `json:"task_catalog"`
		TaskRelationships json.RawMessage   `json:"task_relationships"`
		Cases             []json.RawMessage `json:"cases"`
	}{body.Version, body.Instruction, body.TaskCatalog, body.TaskRelationships, chosen})
	if err != nil {
		return nil, err
	}
	result := append([]byte(attributionprovider.BatchPreamble), partial...)
	if _, err = attributionprovider.ValidateBatchWire(result); err != nil {
		return nil, err
	}
	return result, nil
}
