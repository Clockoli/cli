package clockoli

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestStrategyOpenCodeNativeJoinsCommittedObservationAndRechecksWAL(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(real, "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
CREATE TABLE session(id TEXT,directory TEXT);
CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT);
CREATE INDEX active ON session_message(time_created,session_id,seq,id);
CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);
CREATE INDEX part_message ON part(message_id);
INSERT INTO session VALUES ('fixture-session','/private/project');
INSERT INTO session_message VALUES ('request','fixture-session','user',1,1795600000412,'{}');
INSERT INTO part VALUES ('text','request','fixture-session','{"type":"text","text":"Review the release notes"}',1795600000412);`)
	if err != nil {
		t.Fatal(err)
	}
	source := ai.LocalActivitySource{Harness: "opencode", Type: "sqlite", Path: path}
	start, end := time.UnixMilli(1795600000000).UTC(), time.UnixMilli(1795600000500).UTC()
	if outcome, err := activitycollect.CollectOpenCodeDateRange(ctx, store, source, start, end); err != nil || outcome.Observations != 1 {
		t.Fatalf("collection: %+v %v", outcome, err)
	}
	id, err := store.SourceID(source.Harness, source.Type, source.Path)
	if err != nil {
		t.Fatal(err)
	}
	events, input, err := strategyOpenCodeNative(ctx, store, path, id, start, start, end)
	if err != nil || len(events) != 1 || events[0].Text != "Review the release notes" {
		t.Fatalf("projection: %+v %v", events, err)
	}
	inputs := map[string]committedMatchingInput{"source": input}
	if err := verifyCommittedInputs(ctx, store, inputs); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE part SET data='{"type":"text","text":"Changed after preparation"}' WHERE id='text'`); err != nil {
		t.Fatal(err)
	}
	if err := verifyCommittedInputs(ctx, store, inputs); err == nil {
		t.Fatal("accepted changed native instruction before publication")
	}
}

type unavailableStrategyRunner struct{}

func (unavailableStrategyRunner) RunStructured(context.Context, ap.BatchRequest, []byte) (ap.StructuredResult, error) {
	return ap.StructuredResult{}, ap.ErrUnavailable
}

func TestStrategyAutomaticHistoricalBacklogSurvivesAgeAndProviderFailure(t *testing.T) {
	ctx := context.Background()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	root := filepath.Join(home, "activity")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "claude", "projects", "fixture", "native.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	origin := time.Date(2026, 4, 3, 10, 0, 0, 0, time.UTC)
	now := origin.Add(9 * strategyDay)
	add := func(id, body string, at time.Time) {
		t.Helper()
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = fmt.Fprintf(file, `{"type":"user","uuid":%q,"sessionId":"ordinary","timestamp":%q,"message":{"role":"user","content":%q}}`+"\n",
			id, at.Format(time.RFC3339), body)
		if closeErr := file.Close(); err != nil || closeErr != nil {
			t.Fatalf("append: %v, %v", err, closeErr)
		}
	}
	collect := func() {
		t.Helper()
		s, err := activitystore.Open(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		got, err := activitycollect.Collect(ctx, s, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path})
		if err != nil || got.Status != "complete" {
			t.Fatalf("collect: %+v %v", got, err)
		}
	}
	add("old", "Prepare the release checklist", origin)
	add("host", "<system-reminder>Session metadata only</system-reminder>", origin.Add(strategyDay))
	collect()
	record := func(id, title string, at time.Time) clockolitime.Record {
		return clockolitime.Record{ID: id, ActorKind: "human", ActorID: "github:123", TaskKind: "manual", TaskID: title,
			Title: title, StartUTC: at.Add(-time.Hour), EndUTC: at.Add(time.Hour), KnownMS: at.Add(time.Hour).UnixMilli()}
	}
	tr := clockolitime.TransportSnapshot{
		Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{
			record("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "Release checklist", origin),
			record("01K3X7Q8N8F4J7R2JQZ5AKP1ME", "Update milestone", now.Add(-2*time.Hour)),
		}},
		Repository: clockolitime.RepositoryScope{ID: 42, Branch: "clockoli/users/alice", StorageLogin: "alice", HeadSHA: strings.Repeat("a", 40)},
		Actors:     []clockolitime.TransportActor{{Kind: "human", ID: "github:123", Name: "alice"}},
	}
	report := collectionReport{State: "complete", Harnesses: []collectionHarness{{Harness: "claude", State: "complete", Sources: 1}}}
	run := func(at time.Time, runner ap.StructuredRunner) strategyIncrementalSummary {
		t.Helper()
		result, deferred, err := strategyAutomaticPass(ctx, tr, root, report, map[string]bool{"claude": true}, at, 2, 72*time.Hour, "synthetic-model", runner)
		if deferred != 0 || err != nil {
			t.Fatalf("scheduler: %+v %d %v", result, deferred, err)
		}
		return result
	}
	failed := run(now, unavailableStrategyRunner{})
	if failed.Calls != 1 || failed.Published != 0 || failed.Backlog.Examined != 2 || failed.Backlog.Unprojected != 1 || failed.Backlog.Reason != "historical_pass_deferred" {
		t.Fatalf("historical attempt disappeared: %+v", failed)
	}
	add("fresh", "Update milestone", now.Add(-time.Hour))
	collect()
	runner := &inertStrategyRunner{}
	recovered := run(now.Add(30*time.Minute), runner)
	if recovered.Calls != 2 || recovered.Published != 2 || recovered.Backlog.Published != 1 {
		t.Fatalf("recent and historical did not both progress on restart: %+v", recovered)
	}
	again := run(now.Add(time.Hour), runner)
	if again.Calls != 0 || again.Published != 0 || again.Backlog.Historical != 1 || again.Backlog.Cooling != 1 || again.Backlog.Examined != 0 {
		t.Fatalf("unchanged decisions were not reused: %+v", again)
	}
	later := now.Add(4 * strategyDay)
	tr.Snapshot.Records = append(tr.Snapshot.Records, record("01K3X7Q8N8F4J7R2JQZ5AKP1MF", "Review another deliverable", later.Add(-3*time.Hour)))
	if changed := run(later, runner); changed.Calls != 0 || changed.Published != 0 || changed.Reused != 1 {
		t.Fatalf("ordinary catalog changes resubmitted an unchanged assignment: %+v", changed)
	}
}

func TestStrategyHistoricalBatchWrapAndDayLimit(t *testing.T) {
	var pending []strategyBacklogObservation
	end := time.Date(2026, 2, 12, 0, 0, 0, 0, time.UTC)
	for i := 31; i >= 0; i-- {
		pending = append(pending, strategyBacklogObservation{
			strategyBacklogPosition: strategyBacklogPosition{Priority: 1, At: end.UnixMilli() - 100 + int64(i), Evidence: fmt.Sprint(i)},
			Agent:                   "hermes", End: end})
	}
	pending = append(pending, strategyBacklogObservation{
		strategyBacklogPosition: strategyBacklogPosition{At: end.Add(-2 * strategyDay).UnixMilli(), Evidence: "independent"},
		Agent:                   "claude", End: end.Add(-strategyDay)})
	agents := map[string]bool{"hermes": true, "claude": true}
	batch := strategyHistoricalBatch(pending, strategyBacklogPosition{}, agents, false)
	if len(batch) != strategyHistoricalBatchSize || batch[0].Evidence != "31" {
		t.Fatalf("first bounded batch: %+v", batch)
	}
	batch = strategyHistoricalBatch(pending, batch[len(batch)-1].strategyBacklogPosition, agents, false)
	if len(batch) != strategyHistoricalBatchSize || batch[0].Evidence != "15" {
		t.Fatalf("second bounded batch: %+v", batch)
	}
	batch = strategyHistoricalBatch(pending, batch[len(batch)-1].strategyBacklogPosition, agents, false)
	if len(batch) != 1 || batch[0].Evidence != "independent" {
		t.Fatalf("low-priority independent work starved: %+v", batch)
	}
	if next := strategyHistoricalBatch(pending, batch[0].strategyBacklogPosition, agents, false); len(next) == 0 || next[0].Evidence != "31" {
		t.Fatalf("unresolved work was lost after one sweep: %+v", next)
	}
}

func TestStrategyResourceBlockersAndGeneralWorkAlternate(t *testing.T) {
	resource := []strategyBacklogObservation{{strategyBacklogPosition: strategyBacklogPosition{Priority: 2, Evidence: "bill"}}}
	regular := []strategyBacklogObservation{{strategyBacklogPosition: strategyBacklogPosition{Evidence: "regular"}}}
	var rotation strategyBacklogRotation
	rows, cursor := rotation.next(resource, regular)
	if rows[0].Evidence != "bill" || cursor != &rotation.Resource {
		t.Fatal("resource blocker did not receive the first slot")
	}
	*cursor = rows[0].strategyBacklogPosition
	rows, cursor = rotation.next(resource, regular)
	if rows[0].Evidence != "regular" || cursor != &rotation.strategyBacklogPosition {
		t.Fatal("regular pending work was starved")
	}
	*cursor = rows[0].strategyBacklogPosition
	rows, cursor = rotation.next(resource, regular)
	if rows[0].Evidence != "bill" || cursor.Evidence != "bill" || rotation.Evidence != "regular" {
		t.Fatal("switching queues lost their separate progress")
	}
}
