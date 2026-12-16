package clockoli

import (
	"github.com/Clockoli/cli/internal/attributionsource"
	"strings"
	"testing"
	"time"
)

func TestActionsRunProofRequiresOnePR(t *testing.T) {
	const pr = `{"number":8,"base":{"repo":{"url":"https://api.github.com/repos/acme/build"}},"head":{"ref":"feature"}}`
	const response = `{"id":1,"head_sha":"1234567890abcdef1234567890abcdef12345678","head_branch":"feature","event":"pull_request","repository":{"full_name":"acme/build"},"pull_requests":[` + pr + `]}`
	ok := func(body string) bool {
		return actionProof([]byte(body), "acme/build", "1", "https://github.com/acme/build/pull/8") != ""
	}
	if !ok(response) {
		t.Fatal("unique PR was lost")
	}
	for _, replace := range [][2]string{{pr, pr + "," + pr}, {pr, ""}, {"pull_request", "push"}, {"feature", "unrelated"}, {"acme/build", "evil/project"}, {`"id":1`, `"id":2`}, {`"number":8`, `"number":9`}, {"abcdef", ""}} {
		if ok(strings.Replace(response, replace[0], replace[1], 1)) {
			t.Fatal("ambiguous or unrelated run")
		}
	}
}
func TestFastPlanDoesNotMoveSemanticDeadline(t *testing.T) {
	d := dailyRun{interval: 3 * time.Minute, Started: 160000, ScheduledMatch: 100000, Maintenance: 100000}
	d.Matching = 105000
	change := d.recordChanges([]collectionHarness{{Harness: "hermes", Sources: 1, Observations: 1}}, nil)
	if run, fast := d.planFast(false, change); !run || !fast {
		t.Fatal("new activity did not enter direct pass")
	}
	d.Started = 220000
	if run, _ := d.planFast(false, nil); run {
		t.Fatal("charged early")
	}
	d.Started = 280000
	if run, fast := d.planFast(false, nil); !run || fast {
		t.Fatal("missed semantic deadline")
	}
	d.Pending = nil
	if run, _ := d.planFast(false, nil); run {
		t.Fatal("idle bridge call")
	}
	d.Reason = "bridge_pending"
	if run, _ := d.planFast(true, nil); !run {
		t.Fatal("lost retry")
	}
}

func TestScheduledActionLookupHasSeparateCompletion(t *testing.T) {
	previous := operation
	defer func() { operation = previous }()
	p := &automaticProgress{root: t.TempDir(), context: "scope", fingerprints: map[string]string{"codex\x00/source": "hash", "hermes\x00/source": "hash"}}
	for _, agent := range []string{"codex", "hermes"} {
		e := attributionsource.Entry{Agent: agent, SourcePath: "/source", NativeSessionID: "sid"}
		operation = nil
		before, err := p.name(e)
		operation = &syncOperation{}
		after, e2 := p.name(e)
		if err != nil || e2 != nil || (before != after) != (agent == "codex") {
			t.Fatalf("wrong completion namespace for %s", agent)
		}
	}
}

func TestScheduledPeerGetsIdleDirectSlot(t *testing.T) {
	d := dailyRun{interval: 3 * time.Minute, Started: 160000, ScheduledMatch: 100000, Maintenance: 100000, Recent: true, Pending: map[string]bool{"codex": true}}
	d.Matching = 101000
	if run, fast := d.planFast(false, nil); !run || !fast {
		t.Fatal("lost queued peer")
	}
	d.Started = 280000
	if run, fast := d.planFast(false, nil); !run || fast {
		t.Fatal("peer blocked due inference")
	}
	d.recordChanges([]collectionHarness{{Harness: "codex", State: "unavailable"}}, nil)
	if run, _ := d.planFast(false, nil); run {
		t.Fatal("unavailable source kept queue alive")
	}
}

func TestBusyWakeChargesCollectionAndMatchingSeparately(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	op := syncOperation{Started: now.UnixMilli(), Collected: now.UnixMilli() + 5000, Bridge: now.UnixMilli() + 18000, Published: now.UnixMilli() + 68000, CatchupStarted: now.UnixMilli() + 69000, CatchupCollected: now.UnixMilli() + 75000, Finished: now.UnixMilli() + 75000}
	if e := op.save(root); e != nil {
		t.Fatal(e)
	}
	stats := readOperations(root, now)
	if stats.Wakes != 1 || stats.Collections != 2 || stats.CollectionMS != 11000 || stats.MatchingMS != 51000 || stats.ProviderCalls != 0 {
		t.Fatal(stats)
	}
}

func TestEvidenceUpgradeSchedulesQuietSourcesOnce(t *testing.T) {
	d := dailyRun{}
	prior := []collectionHarness{{Harness: "claude", State: "complete", Sources: 1}, {Harness: "codex", State: "complete", Sources: 2}, {Harness: "hermes", State: "complete", Sources: 3}}
	if changed := d.recordChanges(prior, prior); !changed["claude"] || !changed["codex"] || !changed["hermes"] {
		t.Fatal("missing upgrade", changed)
	}
	d.EvidenceVersion = 2
	d.Pending = nil
	if changed := d.recordChanges(prior, prior); changed["claude"] || !changed["codex"] || !changed["hermes"] {
		t.Fatal("missing or overly broad upgrade", changed)
	}
	d.EvidenceVersion = 4
	d.Pending = nil
	if changed := d.recordChanges(prior, prior); len(changed) != 1 || !changed["codex"] {
		t.Fatal("only Codex continuity changed", changed)
	}
	d.Pending = nil
	if changed := d.recordChanges(prior, prior); len(changed) != 0 {
		t.Fatal("repeat upgrade", changed)
	}
}
