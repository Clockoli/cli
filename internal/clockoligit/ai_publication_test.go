package clockoligit

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/agentrecord"
	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestAIPublishPreservesBrowserChangesAndRecoversAmbiguousPush(t *testing.T) {
	f := setupFixture(t)
	fixtureGit(t, f.bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	writeShadowFixture(t, f, 0)
	root := privateTestRoot(t)
	ctx := context.Background()
	if err := initialize(ctx, root, strings.NewReader(fixtureRemote+"\ny\n"), io.Discard, runCommand); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, connectionDir)
	status := refreshShadow(ctx, dir, time.Now(), true, nil, runCommand)
	if status.State != "ready" {
		t.Fatalf("%+v", status)
	}
	cfg, _, err := readConnection(dir)
	if err != nil {
		t.Fatal(err)
	}
	cached, err := readShadowTree(filepath.Join(dir, shadowCache), cfg)
	if err != nil {
		t.Fatal(err)
	}
	bridge := clockolitime.TransportSnapshot{Repository: clockolitime.RepositoryScope{ID: 123, Branch: fixtureBranch, HeadSHA: status.Head, StorageLogin: cfg.StorageLogin},
		Actors:   []clockolitime.TransportActor{{Kind: "human", ID: "github:42", Name: cfg.StorageLogin}},
		Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: cached.snapshot().Records}}
	if err = bindAttribution(ctx, dir, bridge, runCommand); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC).UnixMilli()
	key := "ar1_" + strings.Repeat("a", 64)
	task := agentrecord.Task{Kind: "github_issue", ID: "url:" + task1, URL: task1}
	rec := agentrecord.Record{Version: 1, SourceKey: key, Agent: "codex", Date: "2026-01-31", Timezone: "UTC", ObservedMS: at, CreatedMS: at, UpdatedMS: at, Tasks: []agentrecord.Task{task}}
	rec.ID, err = agentrecord.NewULID(at)
	if err != nil {
		t.Fatal(err)
	}
	path := agentrecord.Path(rec.Date)
	initial := true
	plan := func(snapshot clockolitime.TransportSnapshot, old AITree) (AIChanges, error) {
		if snapshot.Repository.Branch != fixtureBranch {
			return AIChanges{}, errors.New("wrong scope")
		}
		if len(old.Records) > 0 && old.Records[0].ID != rec.ID {
			return AIChanges{}, errors.New("identity lost")
		}
		if initial && len(old.Records) > 0 {
			return AIChanges{}, nil
		}
		r := rec
		if !initial {
			r.UpdatedMS++
			r.Measurements = []agentrecord.Measurement{{Key: "ar1_" + strings.Repeat("b", 64),
				Kind: "usage", AtMS: at, Requests: []string{key}, Tasks: r.Tasks, Metrics: map[string]agentrecord.Metric{agentrecord.Total: agentrecord.NewMetric(agentrecord.Total, 11)}}}
		}
		b, e := agentrecord.Encode(path, []agentrecord.Record{r})
		if e != nil {
			return AIChanges{}, e
		}
		if string(old.Files[path]) == string(b) {
			return AIChanges{}, nil
		}
		if initial {
			return AIChanges{Files: map[string][]byte{path: b}, Created: 1, InitialParity: true}, nil
		}
		return AIChanges{Files: map[string][]byte{path: b}, Updated: 1, InitialParity: true}, nil
	}
	refs := f.refs(t)
	if _, err = runAI(ctx, dir, "plan", "", plan, runCommand); err != nil {
		t.Fatal(err)
	}
	if err = configureAI(dir, "UTC", true); err != nil {
		t.Fatal(err)
	}
	if refs != f.refs(t) {
		t.Fatal("plan or enable wrote the remote")
	}
	// Unavailable SSH and rejected push leave the previous branch and
	// approval intact. Rejecting receive-pack also simulates interruption
	// after staging the (unreferenced) commit and before the push takes effect.
	t.Setenv("CLOCKOLI_TEST_SSH_FAILURE", "1")
	if _, err = runAI(ctx, dir, "flush", "rev1", plan, runCommand); err == nil {
		t.Fatal("offline publication succeeded")
	}
	t.Setenv("CLOCKOLI_TEST_SSH_FAILURE", "")
	t.Setenv("CLOCKOLI_TEST_READ_ONLY", "1")
	failed, err := runAI(ctx, dir, "flush", "rev1", plan, runCommand)
	if failed.Requests == nil || *failed.Requests != (AIRequestProgress{Published: 0, Eligible: 1}) {
		t.Fatalf("staged progress: %+v", failed.Requests)
	}
	if err == nil || failed.PendingCommit == "" || !failed.Enabled || refs != f.refs(t) {
		t.Fatalf("failed push: %+v %v", failed, err)
	}
	t.Setenv("CLOCKOLI_TEST_READ_ONLY", "")
	browserHead := ""
	pushCalls := 0
	concurrent := func(ctx context.Context, dir string, env []string, limit int, program string, args ...string) (string, error) {
		if program == "git" && slices.Contains(args, "push") {
			pushCalls++
			if pushCalls == 1 {
				writeShadowFixture(t, f, 1)
				browserHead = fixtureGit(t, f.bare, "rev-parse", "refs/heads/"+fixtureBranch)
			}
		}
		return runCommand(ctx, dir, env, limit, program, args...)
	}
	posted, err := runAI(ctx, dir, "flush", "rev1", plan, concurrent)
	if posted.Requests == nil || *posted.Requests != (AIRequestProgress{Published: 1, Eligible: 1}) {
		t.Fatalf("verified progress: %+v", posted.Requests)
	}
	if err != nil || pushCalls != 2 || posted.WriteAccess != "confirmed" || posted.LastCommit == "" || posted.Pending != 0 {
		t.Fatalf("publish: %+v %v pushes=%d", posted, err, pushCalls)
	}
	if got := fixtureGit(t, f.bare, "diff-tree", "--name-only", "--no-commit-id", "-r", browserHead, posted.LastCommit); got != path {
		t.Fatalf("human data changed: %s", got)
	}
	if got := fixtureGit(t, f.bare, "rev-parse", posted.LastCommit+"^"); got != browserHead {
		t.Fatal("browser commit lost")
	}
	noNetwork := func(context.Context, string, []string, int, string, ...string) (string, error) {
		t.Error("unchanged revision attempted Git or SSH")
		return "", errors.New("unexpected command")
	}
	noOpStart := time.Now()
	if _, err = runAI(ctx, dir, "flush", "rev1", plan, noNetwork); err != nil || pushCalls != 2 {
		t.Fatal("unchanged cycle pushed again")
	}
	t.Logf("isolated browser race with a successful retry %dms; unchanged revision %s", posted.ElapsedMS, time.Since(noOpStart))
	initial = false
	unavailable := false
	attempts := 0
	lost := func(ctx context.Context, dir string, env []string, limit int, program string, args ...string) (string, error) {
		if program == "git" && slices.Contains(args, "ls-remote") && unavailable {
			return "", errors.New("network disconnected")
		}
		if program == "git" && slices.Contains(args, "push") {
			attempts++
			raw, e := runCommand(ctx, dir, env, limit, program, args...)
			if e != nil {
				return raw, e
			}
			unavailable = true
			return "", errors.New("lost response after receive")
		}
		return runCommand(ctx, dir, env, limit, program, args...)
	}
	pending, err := runAI(ctx, dir, "flush", "rev2", plan, lost)
	if err == nil || pending.PendingCommit == "" || attempts != 1 {
		t.Fatalf("ambiguous push outcome: %+v %v", pending, err)
	}
	recovered, err := runAI(ctx, dir, "flush", "rev2", plan, runCommand)
	if err != nil || recovered.LastCommit != pending.PendingCommit || recovered.Pending != 0 || recovered.PendingCommit != "" {
		t.Fatalf("lost response replay: %+v %v", recovered, err)
	}
	if fixtureGit(t, f.bare, "rev-parse", "refs/heads/"+fixtureBranch) != recovered.LastCommit {
		t.Fatal("verified ref differs")
	}
	_, err = runAI(ctx, dir, "verify", "", func(_ clockolitime.TransportSnapshot, published AITree) (AIChanges, error) {
		r, err := agentrecord.Analyze(published.Records)
		if err != nil || r.Requests != 1 || r.Metrics[agentrecord.Total] != 11 || len(published.Files) != 1 {
			t.Fatalf("independent read-back: %+v %v", r, err)
		}
		return AIChanges{}, nil
	}, runCommand)
	if err != nil {
		t.Fatal(err)
	}
	// A different AI writer must not be implicitly accepted, even when its
	// record is structurally valid and all human files are untouched.
	fixtureGit(t, f.work, "fetch", f.bare, "refs/heads/"+fixtureBranch)
	fixtureGit(t, f.work, "reset", "--hard", "FETCH_HEAD")
	safe := rec
	safe.UpdatedMS += 3
	raw, err := agentrecord.Encode(path, []agentrecord.Record{safe})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(f.work, filepath.FromSlash(path)), raw, 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.work, "add", "--", path)
	fixtureGit(t, f.work, "commit", "-m", "Foreign AI writer")
	fixtureGit(t, f.work, "push", f.bare, "refs/heads/"+fixtureBranch)
	foreign := f.refs(t)
	if _, err = runAI(ctx, dir, "flush", "rev3", plan, runCommand); err == nil || !strings.Contains(err.Error(), "unexpected AI changes") || f.refs(t) != foreign {
		t.Fatalf("foreign write accepted: %v", err)
	}
	if err = os.Remove(filepath.Join(dir, aiOutputFile)); err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(cfg.LocalRepository); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(cfg.LocalRepository, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, cfg.LocalRepository, "init", "--bare")
	fixtureGit(t, cfg.LocalRepository, "remote", "add", "origin", cfg.Remote)
	fixtureGit(t, cfg.LocalRepository, "config", "remote.origin.promisor", "true")
	fixtureGit(t, cfg.LocalRepository, "config", "remote.origin.partialclonefilter", "blob:none")
	count := 0
	_, err = runAI(ctx, dir, "verify", "", func(_ clockolitime.TransportSnapshot, old AITree) (AIChanges, error) {
		count = len(old.Records)
		if count == 1 && old.Records[0].ID != rec.ID {
			return AIChanges{}, errors.New("lost published identity")
		}
		return AIChanges{}, nil
	}, runCommand)
	if err != nil || count != 1 || f.refs(t) != foreign {
		t.Fatalf("lost bookkeeping read-back: %d %v", count, err)
	}
}
