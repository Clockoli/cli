package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionparity"
	"github.com/Clockoli/cli/internal/attributionprovider"
	ct "github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

// The four-history consent never grants access to another source. The
// additional file must explicitly bind a single destination, actor and provider.
type genericAuthorization struct {
	Destination string            `json:"destination"`
	Login       string            `json:"login"`
	ActorKind   string            `json:"actor_kind"`
	ActorID     string            `json:"actor_id"`
	Provider    string            `json:"inference_provider"`
	Sources     []ai.GenericGrant `json:"sources"`
}
type genericPass struct {
	grant  genericAuthorization
	root   string
	digest [32]byte
	stats  activitycollect.GenericStats
}
type genericMapping struct {
	evidence map[string]PortActivityEvidence
	sources  map[string]activitycollect.GenericProof
}

func genericConfig(root string) (*genericPass, error) {
	path := filepath.Join(root, "generic-grants.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	b, e := runPrivateJSON(path)
	if e != nil || len(b) > 256<<10 {
		return nil, activitystore.ErrConflict
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var a genericAuthorization
	if dec.Decode(&a) != nil || dec.Decode(new(any)) != io.EOF || a.Destination == "" || a.Login == "" || a.ActorID == "" || a.ActorKind == "" || a.Sources == nil || len(a.Sources) > 32 || a.Provider != "codex" && a.Provider != "none" {
		return nil, activitystore.ErrConflict
	}
	return &genericPass{root: root, grant: a, digest: sha256.Sum256(b)}, nil
}

// Reconcile only the independent generic namespaces. A missing grant file
// retires previous opt-ins, without probing any native file.
func collectConfigured(ctx context.Context, root string) (*genericPass, error) {
	g, e := genericConfig(root)
	if e != nil {
		return nil, e
	}
	marker := filepath.Join(root, ".generic-enabled-v1")
	if g == nil {
		if _, err := os.Lstat(marker); errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
	}
	opts := attributionOptions(filepath.Join(root, "activity.sqlite"))
	open := activitystore.OpenExistingWritable
	if g != nil && len(g.grant.Sources) > 0 {
		open = activitystore.Open
	}
	s, e := open(ctx, opts)
	if e != nil {
		return nil, e
	}
	defer s.Close()
	if g == nil || len(g.grant.Sources) == 0 {
		for _, r := range ai.GenericProviders() {
			if _, e = activitycollect.ReconcileMissing(ctx, s, r.Name, nil); e != nil {
				return nil, e
			}
		}
		if e = os.Remove(marker); e != nil && !errors.Is(e, os.ErrNotExist) {
			return nil, e
		}
		return nil, nil
	}
	if _, e = automaticPrivateInput(root, filepath.Base(marker), []byte("v1\n")); e != nil {
		return nil, e
	}
	g.stats, _, e = activitycollect.CollectGeneric(ctx, s, g.grant.Sources, false)
	if e != nil {
		return nil, e
	}
	return g, nil
}

func (g *genericPass) authorized(p AttributionRunPreparation) bool {
	a := g.grant
	return a.Provider == "codex" && a.Destination == p.Destination && a.Login == p.StorageLogin && a.ActorKind == p.ActorKind && a.ActorID == p.ActorID
}

// Bind a prepared batch to the complete authorized inventory, including
// corroboration and project dependencies. No mutations from inside this gate.
func (g *genericPass) verify(ctx context.Context) error {
	current, e := genericConfig(g.root)
	if e != nil || current == nil || current.digest != g.digest {
		return activitystore.ErrConflict
	}
	byPath := map[string]activitycollect.GenericProof{}
	for _, v := range g.stats.Proofs {
		byPath[v.Path] = v
	}
	for _, grant := range g.grant.Sources {
		sources, e := ai.DiscoverGeneric(grant)
		if e != nil {
			return e
		}
		for _, src := range sources {
			_, _, path := src.Location()
			proof, ok := byPath[path]
			if !ok || proof.Dependency != src.Dependency() {
				return activitystore.ErrConflict
			}
			c := proof.Cursor
			read, e := src.Read(ctx, ai.ClockoliJSONLCursor{SourceID: c.SourceIdentity, Offset: c.Offset, SourceSize: c.SourceSize, PrefixSHA256: c.Fingerprint})
			if e != nil || !read.Unchanged {
				return activitystore.ErrConflict
			}
			delete(byPath, path)
		}
	}
	if len(byPath) != 0 {
		return activitystore.ErrConflict
	}
	return nil
}

func (g *genericPass) prepare(ctx context.Context, t ct.TransportSnapshot, w activityWindow, c *attributionRunFlags) (AttributionRunPrepared, [32]byte, error) {
	var result AttributionRunPrepared
	var key [32]byte
	if !g.authorized(c.prepare) {
		return result, key, activitystore.ErrConflict
	}
	c.automatic = true
	c.prepare.MatchingPolicy = attributionparity.GeneralLexicalPolicy
	c.prepare.DB = filepath.Join(g.root, "activity.sqlite")
	c.cacheRoot = filepath.Join(g.root, "cache", "generic-v1")
	for _, dir := range []string{filepath.Dir(c.cacheRoot), c.cacheRoot} {
		if e := incrementalPrivateDir(dir); e != nil {
			return result, key, e
		}
	}
	s, e := activitystore.OpenExistingWritable(ctx, attributionOptions(c.prepare.DB))
	if e != nil {
		return result, key, e
	}
	defer s.Close()
	current, e := genericConfig(g.root)
	if e != nil || current == nil || current.digest != g.digest {
		return result, key, activitystore.ErrConflict
	}
	stats, items, e := activitycollect.CollectGeneric(ctx, s, g.grant.Sources, true)
	if e != nil {
		return result, key, e
	}
	g.stats = stats
	if len(items) == 0 {
		return result, key, errNoEligibleActivity
	}
	tmp, e := os.MkdirTemp(g.root, ".generic-")
	if e != nil {
		return result, key, e
	}
	defer os.RemoveAll(tmp)
	review := genericReview{prepareOnly: true, window: w}
	if e = review.run(ctx, s, t, items, w.End, tmp); e != nil {
		return result, key, e
	}
	if review.Eligible == 0 {
		return result, key, errNoEligibleActivity
	}
	c.generic = &genericMapping{review.evidence, stats.Proofs}
	var payload any
	if json.Unmarshal(review.draft, &payload) != nil {
		return result, key, activitystore.ErrConflict
	}
	projected, e := generalProviderProjection(payload)
	if e != nil {
		return result, key, e
	}
	wire, e := attributionparity.SerializeBatch([]byte(attributionprovider.BatchPreamble), projected)
	if e != nil {
		return result, key, e
	}
	// Keep the ordinary durable marker and cache semantics. Scratch source
	// material is never part of the reusable inference workspace.
	identity, e := json.Marshal([]any{g.digest, c.prepare.MatchingPolicy, c.provider, c.codexModel, portPromptVersion, review.evidence, review.draft, review.trace, wire})
	if e != nil {
		return result, key, e
	}
	key = sha256.Sum256(identity)
	result.Workspace = filepath.Join(c.cacheRoot, fmt.Sprintf("%x", key[:16]))
	result.DB = c.prepare.DB
	result.Port = filepath.Join(result.Workspace, "port")
	batch := filepath.Join(result.Port, "batch")
	result.ProviderCases = review.Pending
	result.Wire = filepath.Join(batch, "provider-wire-stdin.txt")
	for _, dir := range []string{result.Workspace, result.Port, batch} {
		if e = incrementalPrivateDir(dir); e != nil {
			return result, key, e
		}
	}
	for name, data := range map[string][]byte{"provider-wire-stdin.txt": wire, "provider-input-draft-v4.json": review.draft, "preflight-trace-v4.json": review.trace} {
		if _, e = automaticPrivateInput(batch, name, data); e != nil {
			return result, key, e
		}
	}
	artifacts, e := runPreparationArtifacts(result.Workspace)
	if e != nil {
		return result, key, e
	}
	seal, e := json.Marshal(runPreparationSeal{Input: fmt.Sprintf("%x", key), Artifacts: artifacts, ProviderCases: review.Pending})
	if e != nil {
		return result, key, e
	}
	_, e = automaticPrivateInput(result.Workspace, "complete.json", seal)
	return result, key, e
}

func (g *genericPass) match(t ct.TransportSnapshot, w activityWindow, out, diag io.Writer) int {
	ctx := context.Background()
	c, e := automaticSyncScopeForWindow(t, w)
	if e != nil || !g.authorized(c.prepare) || !attributionRunHasConsent() {
		return 1
	}
	c.codexModel, e = automaticCodexModel()
	if e != nil {
		return 1
	}
	c.codexExecutable, e = exec.LookPath("codex")
	if e != nil {
		return 1
	}
	prepared, key, e := g.prepare(ctx, t, w, &c)
	if errors.Is(e, errNoEligibleActivity) {
		return attributionRunReport(out, "no_eligible_activity", 0, "", 0, 0)
	}
	if e != nil {
		return 1
	}
	gate := func() error {
		if !attributionRunHasConsent() {
			return activitystore.ErrConflict
		}
		return g.verify(ctx)
	}
	return runPreparedAttribution(c, prepared, t.Snapshot, nil, key, true, out, diag, gate)
}
