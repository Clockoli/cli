package clockoligit

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestDirectAttributionKeepsScopeAndFollowsNewGitRecords(t *testing.T) {
	f := setupFixture(t)
	fixtureGit(t, f.bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	writeShadowFixture(t, f, 0)
	root := privateTestRoot(t)
	ctx := context.Background()
	if err := initialize(ctx, root, strings.NewReader(fixtureRemote+"\ny\n"), io.Discard, runCommand); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, connectionDir)
	now := time.Now()
	status := refreshShadow(ctx, dir, now, true, nil, runCommand)
	if status.State != "ready" {
		t.Fatalf("shadow: %+v", status)
	}
	if _, state, err := attributionInput(ctx, dir, now, runCommand); state != "scope_unbound" || err == nil {
		t.Fatalf("unbound input accepted: %q %v", state, err)
	}
	cfg, _, err := readConnection(dir)
	if err != nil {
		t.Fatal(err)
	}
	cached, err := readShadowTree(filepath.Join(dir, shadowCache), cfg)
	if err != nil {
		t.Fatal(err)
	}
	bridge := clockolitime.TransportSnapshot{
		Snapshot:   clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: cached.snapshot().Records},
		Repository: clockolitime.RepositoryScope{ID: 99, Branch: fixtureBranch, HeadSHA: status.Head, StorageLogin: "fixture-user"},
		Actors:     []clockolitime.TransportActor{{ID: "github:42", Name: "fixture-user", Kind: "human"}},
	}
	wrong := bridge
	wrong.Actors = []clockolitime.TransportActor{{ID: "github:43", Name: "fixture-user", Kind: "human"}}
	if err := bindAttribution(ctx, dir, wrong, runCommand); err == nil {
		t.Fatal("different actor was bound")
	}
	if err := bindAttribution(ctx, dir, bridge, runCommand); err != nil {
		t.Fatal(err)
	}
	wrong = bridge
	wrong.Repository.ID++
	if err := bindAttribution(ctx, dir, wrong, runCommand); err == nil {
		t.Fatal("an established ledger scope was overwritten")
	}
	if err := writePrivate(dir, shadowDisabled, func(io.Writer) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// The optional shadow diagnostic toggle does not disable an explicitly
	// selected Git source. The input does not even know a bridge path.
	git, state, err := attributionInput(ctx, dir, now.Add(time.Minute), runCommand)
	if err != nil || state != "fresh" || git.Directory != "" || git.Repository != bridge.Repository ||
		len(git.Snapshot.Records) != 2 || git.RemoteTimer == nil || !git.RemoteTimer.IsRunning() ||
		git.Snapshot.PinnedTask() != nil || len(git.RelationshipMetadata) != 0 {
		t.Fatalf("Git input: %+v %q %v", git, state, err)
	}
	writeShadowFixture(t, f, 1)
	updated, state, err := attributionInput(ctx, dir, now.Add(16*time.Minute), runCommand)
	if err != nil || state != "fresh" || updated.Repository.ID != git.Repository.ID ||
		updated.Repository.HeadSHA == git.Repository.HeadSHA || len(updated.Snapshot.Records) != 1 {
		t.Fatalf("incremental Git input: %+v %q %v", updated, state, err)
	}
	t.Setenv("CLOCKOLI_TEST_SSH_FAILURE", "1")
	blocked, state, err := attributionInput(ctx, dir, now.Add(32*time.Minute), runCommand)
	if err == nil || state != "stale" || len(blocked.Snapshot.Records) != 0 {
		t.Fatalf("offline input entered matching: %+v %q %v", blocked, state, err)
	}
	if _, err := os.Stat(filepath.Join(dir, shadowCache)); err != nil {
		t.Fatalf("offline refresh lost cache: %v", err)
	}
}

func TestDirectGitRetainsOnlyStillAuthorizedVerifiedRelationships(t *testing.T) {
	pr, issue := "https://github.com/team/repo/pull/2", "https://github.com/team/repo/issues/1"
	repo := clockolitime.RepositoryScope{ID: 2, Branch: fixtureBranch, StorageLogin: "fixture-user", HeadSHA: strings.Repeat("a", 40)}
	actor := clockolitime.TransportActor{Kind: "human", ID: "github:42", Name: repo.StorageLogin}
	records := []clockolitime.Record{
		{ActorKind: actor.Kind, ActorID: actor.ID, TaskKind: "github_pr", URL: pr},
		{ActorKind: actor.Kind, ActorID: actor.ID, TaskKind: "github_issue", URL: issue},
	}
	metadata := []byte(`{"version":1,"nodes":[],"edges":[{"from":"https://github.com/team/repo/pull/2","to":"https://github.com/team/repo/issues/1","kind":"references","first_known_at":"2026-01-01T08:00:00Z","source":"github","verified":true}]}` + "\n")
	snapshot := ShadowSnapshot{Records: records, Branch: repo.Branch, Login: repo.StorageLogin, Head: repo.HeadSHA}
	cfg := configuration{PersonalBranch: repo.Branch, StorageLogin: repo.StorageLogin, GitHubUserID: 42}
	dir := privateTestRoot(t)
	if err := saveBinding(dir, attributionBinding{Version: 1, Config: cfg, Scope: repo, Actor: actor, Head: repo.HeadSHA, Metadata: metadata}); err != nil {
		t.Fatal(err)
	}
	binding, err := readBinding(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := attributionTransport(snapshot, binding, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	bridge := derived
	bridge.RelationshipMetadata = metadata
	want, err := clockolitime.VerifiedRelationshipGraph(bridge)
	if err != nil {
		t.Fatal(err)
	}
	graph, err := clockolitime.VerifiedRelationshipGraph(derived)
	if err != nil || !bytes.Equal(graph, want) || !strings.Contains(string(graph), "2026-01-01T08:00:00Z") {
		t.Fatalf("verified metadata: %s %v", graph, err)
	}
	withoutEvidence, err := attributionTransport(snapshot, attributionBinding{Scope: repo, Actor: actor}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if graph, err := clockolitime.VerifiedRelationshipGraph(withoutEvidence); err != nil || string(graph) != `{"nodes":[],"edges":[]}` {
		t.Fatalf("missing evidence fabricated a relationship: %s %v", graph, err)
	}
	snapshot.Records = records[:1]
	derived, err = attributionTransport(snapshot, binding, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	graph, err = clockolitime.VerifiedRelationshipGraph(derived)
	if err != nil || string(graph) != `{"nodes":[],"edges":[]}` {
		t.Fatalf("edge to a deleted task survived: %s %v", graph, err)
	}
}
