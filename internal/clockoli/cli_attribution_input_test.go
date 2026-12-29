package clockoli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
)

func TestVerifiedGitRelationshipPayloadParity(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	at := time.Date(2026, 3, 23, 12, 0, 0, 0, time.UTC)
	issue, pr := "https://github.com/team/work/issues/1", "https://github.com/team/work/pull/2"
	p := AttributionRunPreparation{Destination: "github:9:clockoli/users/42", StorageLogin: "fixture", ActorKind: "human", ActorID: "github:42"}
	scope := store.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
	record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: p.ActorKind, ActorID: p.ActorID,
		TaskKind: "github_issue", TaskID: "url:" + issue, URL: issue, Title: "Prepare release notes",
		StartUTC: at.Add(-3 * time.Hour), EndUTC: at.Add(-2 * time.Hour), KnownMS: at.Add(-2 * time.Hour).UnixMilli()}
	second := record
	second.ID, second.TaskKind, second.TaskID, second.URL, second.Title = "01K3X7Q8N8F4J7R2JQZ5AKP1ME", "github_pr", "url:"+pr, pr, "Review release notes"
	input := clockolitime.TransportSnapshot{
		Snapshot:             clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record, second}},
		RelationshipMetadata: []byte(fmt.Sprintf(`{"version":1,"nodes":[],"edges":[{"from":%q,"to":%q,"kind":"closes","first_known_at":"2026-03-23T08:00:00Z","source":"github","verified":true}]}`+"\n", pr, issue)),
	}
	graph, err := clockolitime.VerifiedRelationshipGraph(input)
	if err != nil || !bytes.Contains(graph, []byte(pr)) {
		t.Fatalf("verified graph unavailable: %v", err)
	}
	evidence := []d.Event{
		{Evidence: "initial", Agent: "claude", Root: "session", At: at.Add(-time.Minute).UnixMilli(), Text: "Prepare the release notes"},
		{Evidence: "continue", Agent: "claude", Root: "session", At: at.UnixMilli(), Text: "Continue"},
	}
	prepare := func(source clockolitime.TransportSnapshot) (d.Plan, error) {
		g, e := clockolitime.VerifiedRelationshipGraph(source)
		if e != nil {
			return d.Plan{}, e
		}
		if e = runPreparationTasksWithGraph(ctx, store, p, source.Snapshot, g); e != nil {
			return d.Plan{}, e
		}
		records, _, e := strategyIncrementalCatalog(store, scope, source.Snapshot)
		if e != nil {
			return d.Plan{}, e
		}
		return d.PrepareIncremental(evidence, records, map[string]bool{"continue": true}, at.Add(-24*time.Hour).UnixMilli(), at.Add(time.Minute).UnixMilli(), 2)
	}
	input.Directory = t.TempDir()
	bridge, err := prepare(input)
	if err != nil || len(bridge.Keys) != 2 || len(bridge.Packets) != 1 {
		t.Fatalf("bridge preparation: %v", err)
	}
	task := store.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
	before, found, err := store.AttributionTaskRevision(ctx, task)
	if err != nil || !found {
		t.Fatalf("missing verified task revision: %v", err)
	}
	input.Directory = ""
	git, err := prepare(input)
	if err != nil || !reflect.DeepEqual(git.Keys, bridge.Keys) || len(git.Packets) != 1 ||
		!bytes.Equal(git.Packets[0].IncrementalRequest(), bridge.Packets[0].IncrementalRequest()) {
		t.Fatalf("equivalent verified evidence changed the payload: %v", err)
	}
	after, _, err := store.AttributionTaskRevision(ctx, task)
	if err != nil || before != after {
		t.Fatalf("equivalent evidence invalidated cached task revision: %d → %d, %v", before, after, err)
	}
	// Missing graph evidence cannot manufacture a candidate or enter the
	// frozen Strategy D semantic prompt. Use a fresh ledger for this case.
	input.RelationshipMetadata = nil
	fresh := filepath.Join(root, "no-graph")
	if err := os.Mkdir(fresh, 0700); err != nil {
		t.Fatal(err)
	}
	store, err = activitystore.Open(ctx, activitystore.Options{ConfigDir: fresh, DBPath: filepath.Join(fresh, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	noGraph, err := prepare(input)
	if err != nil || !reflect.DeepEqual(noGraph.Keys, bridge.Keys) || len(noGraph.Packets) != 1 ||
		!bytes.Equal(noGraph.Packets[0].IncrementalRequest(), bridge.Packets[0].IncrementalRequest()) {
		t.Fatalf("missing graph changed semantic evidence: %v", err)
	}
}

func TestAttributionInputDefaultSwitchAndRollback(t *testing.T) {
	root := t.TempDir()
	if mode, err := attributionInputMode(root); mode != "bridge" || err != nil {
		t.Fatalf("default mode: %q %v", mode, err)
	}
	if err := saveAttributionInput(root, "git"); err != nil {
		t.Fatal(err)
	}
	if mode, err := attributionInputMode(root); mode != "git" || err != nil {
		t.Fatalf("Git mode: %q %v", mode, err)
	}
	if err := saveAttributionInput(root, "bridge"); err != nil {
		t.Fatal(err)
	}
	if mode, err := attributionInputMode(root); mode != "bridge" || err != nil {
		t.Fatalf("rollback: %q %v", mode, err)
	}
	if err := os.WriteFile(filepath.Join(root, inputFile), []byte("auto\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if mode, err := attributionInputMode(root); mode != "unavailable" || err == nil {
		t.Fatalf("invalid mode fell back silently: %q %v", mode, err)
	}
}

func TestGitAttributionCalendarIsOptionalAndDoesNotRequestBridge(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "unavailable", "bridge")
	t.Setenv("CLOCKOLI_BRIDGE_DIR", folder)
	git := clockolitime.TransportSnapshot{Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete}}
	limited, pending, err := publishStrategyInputCalendar(git, time.Now(), false)
	if limited || !pending || err != nil {
		t.Fatalf("bridge absence is not an attribution error: %v %v %v", limited, pending, err)
	}
	if _, err = os.Stat(folder); !os.IsNotExist(err) {
		t.Fatalf("optional publication contacted the bridge: %v", err)
	}
	if tr, state, err := loadAttributionInput(context.Background(), "unknown"); err == nil || state != "unavailable" || tr.Directory != "" {
		t.Fatalf("invalid source was not isolated: %+v %q %v", tr, state, err)
	}
}

func TestGitAttributionBindingUsesExistingLedgerIdentity(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	const login = "fixture"
	actor := clockolitime.TransportActor{Kind: "human", ID: "github:42", Name: login}
	repo := clockolitime.RepositoryScope{ID: 99, Branch: "clockoli/users/42", StorageLogin: login}
	at := time.Date(2026, 1, 10, 10, 0, 0, 0, time.UTC)
	record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: actor.Kind, ActorID: actor.ID,
		TaskKind: "github_issue", TaskID: "url:https://github.com/team/work/issues/1", URL: "https://github.com/team/work/issues/1",
		StartUTC: at.Add(-time.Hour), EndUTC: at, KnownMS: at.UnixMilli()}
	tr := clockolitime.TransportSnapshot{Repository: repo, Actors: []clockolitime.TransportActor{actor},
		Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}}}
	if err := store.ImportClockoliSnapshot(ctx, activitystore.TimeImportScope{Destination: fmt.Sprintf("github:%d:%s", repo.ID, repo.Branch),
		StorageLogin: login, ActorKind: actor.Kind, ActorID: actor.ID, CompleteIndexValidated: true}, tr.Snapshot); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := verifyGitLedgerScope(ctx, root, tr); err != nil {
		t.Fatal(err)
	}
	tr.Repository.ID++
	if err := verifyGitLedgerScope(ctx, root, tr); err == nil {
		t.Fatal("a different numeric repository scope passed the ledger proof")
	}
	tr.Repository.ID--
	tr.Snapshot.Records[0].TaskID = "url:https://github.com/team/work/issues/2"
	if err := verifyGitLedgerScope(ctx, root, tr); err == nil {
		t.Fatal("a different task passed the ledger proof")
	}
}
