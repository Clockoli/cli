package clockoligit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

const attributionBindingFile = "attribution-binding.json"

type attributionBinding struct {
	Version  int
	Config   configuration
	Scope    clockolitime.RepositoryScope
	Actor    clockolitime.TransportActor
	Head     string
	Metadata []byte
	Native   bool `json:",omitempty"`
}

// BindAttribution preserves the existing numeric repository and actor scope.
// The sealed generation must be from the configured personal branch lineage.
func BindAttribution(ctx context.Context, bridge clockolitime.TransportSnapshot, confirmedRepository string) error {
	dir, err := connectionPath()
	if err != nil {
		return err
	}
	cfg, _, err := readConnection(dir)
	if err != nil {
		return err
	}
	if !strings.EqualFold(confirmedRepository, cfg.Repository) {
		return errors.New("confirm the Git repository coordinates shown in Clockoli Settings")
	}
	return bindAttribution(ctx, dir, bridge, runCommand)
}

func bindAttribution(ctx context.Context, dir string, bridge clockolitime.TransportSnapshot, runner commandRunner) error {
	cfg, _, err := readConnection(dir)
	if err != nil {
		return err
	}
	scope := bridge.Repository
	if scope.ID <= 0 || scope.ID > maxSafeInteger || scope.Branch != cfg.PersonalBranch || scope.StorageLogin != cfg.StorageLogin ||
		!oidPattern.MatchString(scope.HeadSHA) || bridge.Snapshot.Completeness != clockolitime.Complete || len(bridge.Actors) != 1 ||
		!configuredActor(cfg, bridge.Actors[0]) {
		return errors.New("sealed bridge scope does not match the Git connection")
	}
	if _, err := clockolitime.VerifiedRelationshipGraph(bridge); err != nil {
		return err
	}
	status := refreshGitInput(ctx, dir, time.Now(), false, nil, runner, false)
	if status.State != "ready" || status.Freshness != "fresh" {
		return errors.New("refresh the configured Git connection before binding attribution")
	}
	lock, err := lockShadow(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	existing, existingErr := readBinding(dir, cfg)
	if existingErr != nil && !errors.Is(existingErr, os.ErrNotExist) {
		return errors.New("the existing attribution binding is unreadable")
	}
	if existingErr == nil && (existing.Scope.ID != scope.ID || existing.Actor != bridge.Actors[0]) {
		return errors.New("connection already binds a different attribution ledger scope")
	}
	cache, err := readShadowTree(filepath.Join(dir, shadowCache), cfg)
	if err != nil || cache.Head != status.Head {
		return errors.New("Git snapshot changed during binding")
	}
	ctx, cancel := context.WithTimeout(ctx, shadowTimeout)
	defer cancel()
	if !checkPersonalAncestry(ctx, cfg, scope.HeadSHA, cache.Head, runner) {
		return errors.New("the sealed revision is not a verified ancestor of the configured personal branch")
	}
	if existingErr == nil && !checkPersonalAncestry(ctx, cfg, existing.Head, cache.Head, runner) {
		return errors.New("the new binding would move backwards or across verified Git history")
	}
	return saveBinding(dir, attributionBinding{Version: 1, Config: cfg, Scope: scope,
		Actor: bridge.Actors[0], Head: cache.Head, Metadata: bridge.RelationshipMetadata})
}

func configuredActor(cfg configuration, a clockolitime.TransportActor) bool {
	return a.Kind == "human" && a.Name == cfg.StorageLogin && a.ID == "github:"+strconv.FormatInt(cfg.GitHubUserID, 10)
}

func saveBinding(dir string, b attributionBinding) error {
	return writePrivate(dir, attributionBindingFile, func(w io.Writer) error { return json.NewEncoder(w).Encode(b) })
}

func readBinding(dir string, cfg configuration) (attributionBinding, error) {
	var b attributionBinding
	err := readPrivate(filepath.Join(dir, attributionBindingFile), 480<<10, func(r io.Reader) error {
		decoder := json.NewDecoder(r)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&b); err != nil {
			return err
		}
		if decoder.Decode(new(any)) != io.EOF {
			return errors.New("unexpected binding content")
		}
		return nil
	})
	if err == nil && (b.Version != 1 || b.Config != cfg || !configuredActor(cfg, b.Actor) || !oidPattern.MatchString(b.Head) ||
		!oidPattern.MatchString(b.Scope.HeadSHA) || b.Scope.ID < 0 || b.Scope.ID > maxSafeInteger || b.Native != (b.Scope.ID == 0) ||
		b.Scope.Branch != cfg.PersonalBranch || b.Scope.StorageLogin != cfg.StorageLogin) {
		err = errors.New("invalid Git attribution binding")
	}
	return b, err
}

func AttributionBound() bool {
	dir, err := connectionPath()
	if err != nil {
		return false
	}
	cfg, _, err := readConnection(dir)
	if err != nil {
		return false
	}
	_, err = readBinding(dir, cfg)
	return err == nil
}

// AttributionInput never opens a bridge directory. Unavailable or stale Git
// data may stay cached for diagnostics but cannot mutate the attribution ledger.
func AttributionInput(ctx context.Context) (clockolitime.TransportSnapshot, string, error) {
	dir, err := connectionPath()
	if err != nil {
		return clockolitime.TransportSnapshot{}, "configuration_unavailable", err
	}
	return attributionInput(ctx, dir, time.Now(), runCommand)
}

func attributionInput(ctx context.Context, dir string, now time.Time, runner commandRunner) (clockolitime.TransportSnapshot, string, error) {
	var zero clockolitime.TransportSnapshot
	cfg, _, err := readConnection(dir)
	if err != nil {
		return zero, "configuration_unavailable", err
	}
	binding, err := readBinding(dir, cfg)
	if err != nil {
		return zero, "scope_unbound", err
	}
	status := refreshGitInput(ctx, dir, now, false, nil, runner, false)
	if status.State != "ready" || status.Freshness != "fresh" || status.Verified == nil {
		state := status.Freshness
		if status.State == "disabled" {
			state = "disabled"
		}
		return zero, state, errors.New("Git time input unavailable")
	}
	lock, err := lockShadow(dir)
	if err != nil {
		return zero, "git_busy", err
	}
	defer lock.Close()
	binding, err = readBinding(dir, cfg)
	if err != nil {
		return zero, "scope_unbound", err
	}
	cache, err := readShadowTree(filepath.Join(dir, shadowCache), cfg)
	if err != nil || cache.Head != status.Head || cache.Default != status.DefaultHead {
		return zero, "snapshot_unavailable", errors.New("Git time snapshot changed or is missing")
	}
	ctx, cancel := context.WithTimeout(ctx, shadowTimeout)
	defer cancel()
	if !checkPersonalAncestry(ctx, cfg, binding.Head, cache.Head, runner) {
		return zero, "lineage_unverified", errors.New("personal Git history diverged or could not be verified")
	}
	transport, err := attributionTransport(cache.snapshot(), binding, *status.Verified)
	if err != nil {
		return zero, "invalid_snapshot", err
	}
	if binding.Head != cache.Head {
		binding.Head = cache.Head
		if err := saveBinding(dir, binding); err != nil {
			return zero, "scope_save_failed", err
		}
	}
	return transport, "fresh", nil
}

func checkPersonalAncestry(ctx context.Context, cfg configuration, before, after string, runner commandRunner) bool {
	if before == after {
		return true
	}
	client := gitClient{dir: cfg.LocalRepository, env: gitEnvironment(), run: runner}
	isAncestor := func() bool {
		_, err := client.git(ctx, "--no-lazy-fetch", "merge-base", "--is-ancestor", before, after)
		return err == nil
	}
	if isAncestor() {
		return true
	}
	ref, err := parseReference(cfg.Remote)
	if err != nil {
		return false
	}
	login, err := client.useSSH(ctx, ref)
	if err != nil || !strings.EqualFold(login, cfg.GitHubLogin) {
		return false
	}
	url, err := client.git(ctx, "remote", "get-url", "--all", "origin")
	if err != nil || strings.TrimSpace(url) != cfg.Remote {
		return false
	}
	// Normal ingestion is shallow. Bounded metadata-only history is needed
	// only when an older same-scope checkpoint is not connected locally.
	localRef := "refs/clockoli-shadow/lineage"
	_, err = client.git(ctx, "fetch", "--depth=64", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance",
		"--filter=blob:none", "--no-recurse-submodules", "--refmap=", "origin", "+refs/heads/"+cfg.PersonalBranch+":"+localRef)
	if err != nil {
		return false
	}
	latest, err := client.git(ctx, "rev-parse", "--verify", localRef)
	return err == nil && strings.TrimSpace(latest) == after && isAncestor()
}

func attributionTransport(snapshot ShadowSnapshot, b attributionBinding, seen time.Time) (clockolitime.TransportSnapshot, error) {
	t := clockolitime.TransportSnapshot{ObservedAt: seen, Repository: b.Scope,
		Actors:   []clockolitime.TransportActor{b.Actor},
		Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: snapshot.Records}}
	if b.Native {
		t.GitLedgerDestination = "git:ssh:" + strings.ToLower(b.Config.Remote) + ":" + b.Config.PersonalBranch
	}
	if snapshot.Login != b.Scope.StorageLogin || snapshot.Branch != b.Scope.Branch || !oidPattern.MatchString(snapshot.Head) {
		return t, errors.New("Git time snapshot has a different scope")
	}
	t.Repository.HeadSHA = snapshot.Head
	for _, record := range snapshot.Records {
		if record.ActorKind != b.Actor.Kind || record.ActorID != b.Actor.ID {
			return t, errors.New("Git time record has a different actor")
		}
	}
	if snapshot.Active != nil {
		if snapshot.Active.ActorKind != b.Actor.Kind || snapshot.Active.ActorID != b.Actor.ID {
			return t, errors.New("Git active timer has a different actor")
		}
		t.RemoteTimer = clockolitime.GitRunningRecord(*snapshot.Active)
	}
	var err error
	t.RelationshipMetadata, err = clockolitime.FilterVerifiedRelationshipMetadata(b.Metadata, t.Snapshot.Records)
	return t, err
}

// BindLedgerAttribution uses a caller-verified existing ledger scope. The
// confirmed coordinates are still required because Git transport has no
// numeric repository ID and a fork can share the same commit and record IDs.
func BindLedgerAttribution(ctx context.Context, confirmedRepository string, repoID int64, verify func(clockolitime.TransportSnapshot) error) error {
	if repoID <= 0 {
		return errors.New("the existing numeric ledger scope is required")
	}
	dir, err := connectionPath()
	if err != nil {
		return err
	}
	return bindConfiguredAttribution(ctx, dir, confirmedRepository, repoID, verify, runCommand)
}

// BindNativeAttribution is for a ledger without a previous bridge scope. SSH,
// verified ownership and a complete personal tree establish its identity.
func BindNativeAttribution(ctx context.Context, repository string) error {
	dir, err := connectionPath()
	if err != nil {
		return err
	}
	return bindConfiguredAttribution(ctx, dir, repository, 0, func(clockolitime.TransportSnapshot) error { return nil }, runCommand)
}

func bindConfiguredAttribution(ctx context.Context, dir, confirmedRepository string, repoID int64, verify func(clockolitime.TransportSnapshot) error, runner commandRunner) error {
	cfg, _, err := readConnection(dir)
	if err != nil {
		return err
	}
	if !strings.EqualFold(confirmedRepository, cfg.Repository) || repoID < 0 || repoID > maxSafeInteger {
		return errors.New("the verified ledger scope and confirmed Git repository are required")
	}
	status := refreshGitInput(ctx, dir, time.Now(), false, nil, runner, false)
	if status.State != "ready" || status.Freshness != "fresh" || status.Verified == nil {
		return errors.New("refresh the configured Git connection before binding attribution")
	}
	lock, err := lockShadow(dir)
	if err != nil {
		return err
	}
	defer lock.Close()

	if existing, err := readBinding(dir, cfg); !errors.Is(err, os.ErrNotExist) {
		if err != nil || existing.Scope.ID != repoID {
			return errors.New("connection has an unreadable or different attribution binding")
		}
		return nil
	}
	tree, err := readShadowTree(filepath.Join(dir, shadowCache), cfg)
	if err != nil || tree.Head != status.Head {
		return errors.New("Git snapshot changed during binding")
	}
	actor := clockolitime.TransportActor{Kind: "human", ID: "github:" + strconv.FormatInt(cfg.GitHubUserID, 10), Name: cfg.StorageLogin}
	scope := clockolitime.RepositoryScope{ID: repoID, Branch: cfg.PersonalBranch, HeadSHA: tree.Head, StorageLogin: cfg.StorageLogin}
	binding := attributionBinding{Version: 1, Config: cfg, Scope: scope, Actor: actor, Head: tree.Head, Native: repoID == 0}
	transport, err := attributionTransport(tree.snapshot(), binding, *status.Verified)
	if err != nil {
		return err
	}
	if err := verify(transport); err != nil {
		return err
	}
	return saveBinding(dir, binding)
}
