package clockoli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestStrategyIncrementalNewTaskReconsidersOnlyPlausibleUnrelated(t *testing.T) {
	f := newManualStrategyFixture(t)
	path := filepath.Join(f.root, "review.jsonl")
	input := []struct {
		session, text string
	}{
		{"same", "The export checksum fails on empty bundles"},
		{"same", "Compare the before and after results"},
		{"same", "Switch to release work"},
		{"same", "Update the checklist"},
		{"different", "A checksum for the camera settings"},
		{"other", "Book my train"},
	}
	source, err := f.store.SourceID("claude", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	var events []d.Event
	var native []byte
	for i, row := range input {
		at := f.at.Add(time.Duration(i) * time.Minute)
		evidence := f.store.ScopedID("observation", source, fmt.Sprint(len(native)), "message", "user")
		events = append(events, d.Event{Agent: "claude", Root: row.session, Session: row.session, Evidence: evidence, At: at.UnixMilli(), Text: row.text})
		native = append(native, fmt.Sprintf(`{"type":"user","sessionId":%q,"timestamp":%q,"message":{"role":"user","content":%q}}`+"\n", row.session, at.Format(time.RFC3339), row.text)...)
	}
	if err := os.WriteFile(path, native, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := activitycollect.Collect(f.ctx, f.store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}); err != nil {
		t.Fatal(err)
	}
	run := func(at time.Time, runner *inertStrategyRunner) strategyIncrementalSummary {
		t.Helper()
		s, err := strategyExecuteIncremental(f.ctx, f.store, f.scope, "inert", f.root, runner, events, f.records, f.taskIDs, f.at.Add(-time.Hour), at, 2, 72*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := &inertStrategyRunner{response: []byte(`{"sessions":[{"id":"S1","primary":"unrelated","exceptions":[{"first":"Q3","last":"Q3","owner":["T1"]}]},{"id":"S2","primary":"unrelated","exceptions":[]},{"id":"S3","primary":"unrelated","exceptions":[]}]}`)}
	if s := run(f.at.Add(10*time.Minute), first); s.Published != 6 || first.calls != 1 {
		t.Fatalf("initial decisions: %+v", s)
	}

	scope := activitystore.TimeImportScope{Destination: "local:fixture", StorageLogin: "alice", ActorKind: "human", ActorID: "github:123", CompleteIndexValidated: true}
	old := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: scope.ActorKind, ActorID: scope.ActorID, TaskKind: "manual", TaskID: "release", Title: "Release work", URL: "https://example.test/release", StartUTC: f.at.Add(-time.Hour), EndUTC: f.at.Add(time.Hour), KnownMS: f.at.Add(-time.Hour).UnixMilli()}
	added := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1ME", ActorKind: scope.ActorKind, ActorID: scope.ActorID, TaskKind: "manual", TaskID: "checksum", Title: "Repair export checksum · Issue #43 · acme/parcel", URL: "https://example.test/checksum", StartUTC: f.at.Add(12 * time.Minute), EndUTC: f.at.Add(17 * time.Minute), KnownMS: f.at.Add(17 * time.Minute).UnixMilli()}
	snapshot := clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{old, added}}
	if err := f.store.ImportClockoliSnapshot(f.ctx, scope, snapshot); err != nil {
		t.Fatal(err)
	}
	f.records, f.taskIDs, err = strategyIncrementalCatalog(f.store, f.scope, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	addedID := f.taskIDs[f.records[1].Key]
	if _, err := f.store.UpsertAttributionTask(f.ctx, activitystore.AttributionTask{ID: addedID, Text: added.Title}, 0); err != nil {
		t.Fatal(err)
	}
	inert := &inertStrategyRunner{response: []byte(`{"sessions":[{"id":"S1","primary":"unrelated","exceptions":[]}]}`)}
	if s := run(f.at.Add(16*time.Minute), inert); s.Cases != 0 || inert.calls != 0 {
		t.Fatalf("task was considered before it entered the catalog: %+v", s)
	}
	if s := run(f.at.Add(20*time.Minute), inert); s.Reviewed != 2 || s.Cases != 2 || s.Published != 2 || inert.calls != 1 {
		t.Fatalf("targeted review: %+v, calls=%d", s, inert.calls)
	}
	var request d.Packet
	if err := json.Unmarshal([]byte(strings.SplitN(string(inert.prompts[0]), "DATA:\n", 2)[1]), &request); err != nil {
		t.Fatal(err)
	}
	if len(request.Sessions) != 1 || len(request.Sessions[0].Evaluate) != 2 {
		t.Fatalf("unexpected review packet: %+v", request.Sessions)
	}
	for i, turn := range request.Sessions[0].Evaluate {
		if turn.Text != input[i].text {
			t.Fatalf("unexpected case %d: %+v", i, turn)
		}
	}
	for i, event := range events {
		state, found, err := f.store.ReadReconciliationCaseSnapshot(f.ctx, f.scope, event.Evidence, "strategy-d", "inert", "session-d")
		want := int64(1)
		if i < 2 {
			want = 2
		}
		if err != nil || !found || state.Version != want {
			t.Fatalf("unexpected decision change at %d: %+v %t %v", i, state, found, err)
		}
	}
	if s := run(f.at.Add(21*time.Minute), inert); s.Calls != 0 || s.Cases != 0 || inert.calls != 1 {
		t.Fatalf("unchanged catalog repeated classifications: %+v", s)
	}
	delayed, err := strategySelectCases(f.ctx, f.store, f.scope, "inert", events, f.records, f.taskIDs,
		f.at.Add(-time.Hour).UnixMilli(), f.at.Add(73*time.Hour).UnixMilli(), 2, (72 * time.Hour).Milliseconds())
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events[3:] {
		if delayed.Selected[event.Evidence] {
			t.Fatal("a catalog addition queued an unrelated case after the normal delay")
		}
	}
}

func TestStrategyReviewLongContinuationAndIndependentTopic(t *testing.T) {
	phrases := map[string]string{"export checksum": "first", "release work": "second"}
	var anchor strategyReviewAnchor
	at := time.Now().UnixMilli()
	observe := func(i int, text string, unsafe bool) map[string]bool {
		return anchor.observe(d.Event{At: at + int64(i)*time.Minute.Milliseconds(), Text: text, Unsafe: unsafe}, phrases, 2)
	}
	if !observe(0, "Repair the export checksum", false)["first"] {
		t.Fatal("missing subject")
	}
	for i := 1; i <= 60; i++ {
		if !observe(i, "Run the next case", false)["first"] {
			t.Fatalf("lost the subject at follow-up %d", i)
		}
	}
	if !observe(61, "Switch to release work", false)["second"] || observe(62, "Check it again", false)["first"] {
		t.Fatal("previous task inherited after explicit switch")
	}
	if len(observe(63, strings.Repeat("Plan a weekend trip with my family. ", 6), false)) != 0 ||
		len(observe(64, "What should I book next?", false)) != 0 {
		t.Fatal("personal subject inherited a previous task")
	}
	if !observe(65, "Return to the export checksum", false)["first"] || len(observe(66, "unsafe", true)) != 0 ||
		len(observe(67, "Try again", false)) != 0 {
		t.Fatal("an unsafe context boundary carried task evidence")
	}
}
