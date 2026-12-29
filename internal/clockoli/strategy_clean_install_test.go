package clockoli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	d "github.com/Clockoli/cli/internal/strategyd"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestStrategyInitialBoundaryKeepsVerifiedNativeWork(t *testing.T) {
	f := newManualStrategyFixture(t)
	path := filepath.Join(f.root, "crossing.jsonl")
	cut := f.at
	start, end := cut.Add(-24*time.Hour), cut.Add(time.Hour)
	nativeLine := func(at time.Time, role, text string) string {
		return fmt.Sprintf(`{"type":%q,"sessionId":"crossing","timestamp":%q,"message":{"role":%q,"content":%q}}`+"\n", role, at.Format(time.RFC3339), role, text)
	}
	before := nativeLine(cut.Add(-time.Hour), "user", "Build the parcel export")
	// A technical event is invisible to extraction. Also simulate a missing
	// eligible user row at its offset to exercise per-record join handling.
	absent := nativeLine(cut.Add(time.Minute), "user", "Host envelope without a matching ledger row")
	actual := nativeLine(cut.Add(2*time.Minute), "user", "Run the smoke tests")
	if err := os.WriteFile(path, []byte(before+absent+actual), 0600); err != nil {
		t.Fatal(err)
	}
	src := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	if _, err := activitycollect.CollectDateRange(f.ctx, f.store, src, cut.Add(2*time.Minute), end); err != nil {
		t.Fatal(err)
	}
	sourceID, err := f.store.SourceID(src.Harness, src.Type, path)
	if err != nil {
		t.Fatal(err)
	}
	cursor, found, err := f.store.Cursor(f.ctx, sourceID)
	if err != nil || !found {
		t.Fatalf("cursor: %+v %t %v", cursor, found, err)
	}
	prefix := ai.NewCommittedJSONL(path, ai.ClockoliJSONLCursor{Offset: cursor.Offset, SourceSize: cursor.SourceSize, PrefixSHA256: cursor.Fingerprint, SourceID: cursor.SourceIdentity})
	entries := map[string]attributionsource.Entry{"C1": {Agent: "claude", SourcePath: path, Prefix: prefix}}
	layout := "2006-01-02T15:04:05.000Z"
	raw, err := attributionsource.Extract(f.ctx, attributionsource.ExtractConfig{Sources: entries, IdentityKey: []byte(strings.Repeat("k", 32)), CohortStartUTC: start.Format(layout), CutoffUTC: end.Format(layout)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strategyIncrementalEvents(f.ctx, f.store, raw, entries, start, end); err == nil {
		t.Fatal("legacy source-level conflict was not reproduced")
	}
	events, err := strategyIncrementalEvents(f.ctx, f.store, raw, entries, start, end, cut)
	if err != nil || len(events) != 2 || !events[0].ContextOnly || events[1].ContextOnly {
		t.Fatalf("projection: %+v %v", events, err)
	}
	plan, err := d.PrepareIncremental(events, f.records, map[string]bool{events[1].Evidence: true}, start.UnixMilli(), end.UnixMilli(), 2)
	if err != nil || len(plan.Events) != 1 || len(plan.Packets) != 1 {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	session := plan.Packets[0].Sessions[0]
	if len(session.Context) != 1 || len(session.Evaluate) != 1 || !strings.Contains(session.Context[0].Text, "parcel export") {
		t.Fatalf("context: %+v", session)
	}
	if _, found, err := f.store.ReconciliationObservationByID(f.ctx, events[0].Evidence); err != nil || found {
		t.Fatalf("preceding context imported to ledger: %t %v", found, err)
	}
}

func TestStrategyReviewUsesDecisionAgeAndMaterialContext(t *testing.T) {
	f := newManualStrategyFixture(t)
	first := &inertStrategyRunner{response: []byte(`{"sessions":[{"id":"S1","primary":"unrelated","exceptions":[]}]}`)}
	decided := f.at.Add(4 * 24 * time.Hour)
	f.asOf = decided
	if result, err := f.run("inert", first); err != nil || result.Calls != 1 {
		t.Fatalf("first decision: %+v %v", result, err)
	}
	changed := append([]d.Record(nil), f.records...)
	changed[0].Start += time.Minute.Milliseconds()
	changed[0].End -= time.Minute.Milliseconds()
	check := func(at time.Time, events []d.Event) strategyCaseSelection {
		t.Helper()
		sel, err := strategySelectCases(f.ctx, f.store, f.scope, "inert", events, changed, f.taskIDs, f.at.Add(-time.Hour).UnixMilli(), at.UnixMilli(), 2, (72 * time.Hour).Milliseconds(), strategySelectionOptions{preserveAssigned: true})
		if err != nil {
			t.Fatal(err)
		}
		return sel
	}
	for _, at := range []time.Time{decided.Add(30 * time.Minute), decided.Add(73 * time.Hour)} {
		if selected := check(at, f.events); len(selected.Selected) != 0 || selected.Reused != 2 {
			t.Fatalf("rolling intervals caused review: %+v", selected)
		}
	}
	events := append([]d.Event(nil), f.events...)
	events[0].Text = "The previous parcel export approval has changed"
	early := check(decided.Add(30*time.Minute), events)
	if early.Selected[events[1].Evidence] || early.Deferred != 1 {
		t.Fatalf("original request age bypassed decision cooldown: %+v", early)
	}
	late := check(decided.Add(72*time.Hour), events)
	if !late.Selected[events[1].Evidence] {
		t.Fatalf("material context did not qualify: %+v", late)
	}
}

func TestStrategyOldLocalValidationWithoutReceiptCanRecoverOnce(t *testing.T) {
	f := newManualStrategyFixture(t)
	f.events[0].Text = "Inspect the /users/lookup API route"
	f.events[1].Text = "Read the file /Users/example/Private/data.json"
	model := "inert"
	initial, err := strategySelectCases(f.ctx, f.store, f.scope, model, f.events, f.records, f.taskIDs, f.at.Add(-time.Hour).UnixMilli(), f.asOf.UnixMilli(), 2, (72 * time.Hour).Milliseconds())
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range f.events {
		ob, found, err := f.store.ReconciliationObservationByID(f.ctx, event.Evidence)
		if err != nil || !found {
			t.Fatalf("native observation: %t %v", found, err)
		}
		contextID := initial.ContextIDs[event.Evidence]
		set := activitystore.ReconciliationCandidateSet{ScopeID: f.scope, EvidenceID: event.Evidence, AlgorithmVersion: "strategy-d", ModelID: model, PromptVersion: "session-d", SourceID: ob.SourceID, SourceCursor: ob.SourceCursor, ScopeRevision: 1, CandidateSetID: f.store.ScopedID("old-local-rejection", event.Evidence), ContextID: contextID, CaseContextID: contextID, InstructionDigest: initial.InstructionDigests[event.Evidence], SemanticState: d.TechnicalFailure}
		if err := f.store.PublishReconciliationCandidateSet(f.ctx, set); err != nil {
			t.Fatal(err)
		}
	}
	runner := &inertStrategyRunner{}
	recovered, err := f.run(model, runner)
	if err != nil || recovered.Calls != 1 || recovered.Published != 2 || recovered.Withheld != 1 {
		t.Fatalf("local retry: %+v %v", recovered, err)
	}
	if strings.Contains(string(runner.prompts[0]), "/Users/example") {
		t.Fatal("private local path reached provider")
	}
	again, err := f.run(model, runner)
	if err != nil || again.Calls != 0 || runner.calls != 1 {
		t.Fatalf("local retry repeated: %+v %v", again, err)
	}
}

func TestStrategyGeneratedTurnWithdrawsExistingRecordWithoutInference(t *testing.T) {
	f := newManualStrategyFixture(t)
	model := "inert"
	runner := &inertStrategyRunner{}
	if got, err := f.run(model, runner); err != nil || got.Published != 2 {
		t.Fatalf("seed: %+v %v", got, err)
	}
	f.events[0].Excluded = true
	f.events[0].Text = ""
	if got, err := f.run(model, runner); err != nil || got.Published != 1 || got.Calls != 0 || runner.calls != 1 {
		t.Fatalf("withdrawal: %+v %v", got, err)
	}
	work, err := f.store.GitPublicationWork(f.ctx, f.scope, f.asOf.UnixMilli())
	if err != nil || !work.Unrelated[f.events[0].Evidence] || work.Unrelated[f.events[1].Evidence] {
		t.Fatalf("Git withdrawal: %+v %v", work, err)
	}
	if got, err := f.run(model, runner); err != nil || got.Published != 0 || got.Calls != 0 {
		t.Fatalf("withdrawal repeated: %+v %v", got, err)
	}
}
