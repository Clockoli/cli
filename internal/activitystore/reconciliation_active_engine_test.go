//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"errors"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestSemanticEngineActivationTransfersResourcesWithoutDeletingHistory(t *testing.T) {
	s, opts, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	b.Observations[0].Role = "user"
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	a := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	c := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1ME", "https://github.com/org/repo/issues/2", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, a, c)); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(q) == 0 {
		t.Fatal(err)
	}
	scope := q[0].ScopeID
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	makeSet := func(record clockolitime.Record, algorithm string) ReconciliationCandidateSet {
		task := s.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
		if _, e := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "synthetic task"}, 0); e != nil {
			t.Fatal(e)
		}
		contextID := s.ScopedID("context", algorithm)
		setID := s.ScopedID("set", algorithm)
		d := ReconciliationDecision{ID: s.ScopedID("decision", algorithm), EvidenceID: b.Observations[0].ID, ContextID: contextID, TaskID: task, CandidateID: s.ScopedID("candidate", algorithm), CandidateSetID: setID, ModelID: "test", PromptVersion: "session-d", AlgorithmVersion: algorithm, TaskRevision: 1, ScopeID: scope, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "semantic", Outcome: "linked", SemanticState: "assigned", Links: []string{task}}
		return ReconciliationCandidateSet{ScopeID: scope, EvidenceID: d.EvidenceID, AlgorithmVersion: algorithm, ModelID: d.ModelID, PromptVersion: d.PromptVersion, CandidateSetID: setID, ContextID: contextID, CaseContextID: s.ScopedID("case", algorithm), InstructionDigest: s.ScopedID("instruction", algorithm), SourceID: source, SourceCursor: cursor, ScopeRevision: 1, SemanticState: "assigned", Decisions: []ReconciliationDecision{d}}
	}
	old := makeSet(a, "old-mvp")
	next := makeSet(c, "strategy-d")
	if err := s.PublishReconciliationCandidateSet(ctx, old); err != nil {
		t.Fatal(err)
	}
	if snapshot, ok, err := s.ReadReconciliationCaseSnapshot(ctx, scope, old.EvidenceID, old.AlgorithmVersion, old.ModelID, old.PromptVersion); err != nil || !ok || snapshot.Version != 1 || snapshot.ContextID != old.CaseContextID || snapshot.InstructionDigest != old.InstructionDigest || snapshot.State != "assigned" || snapshot.Retired {
		t.Fatalf("native case cache: %+v, %t, %v", snapshot, ok, err)
	}
	linked := func(want string) {
		t.Helper()
		rows, e := s.db.QueryContext(ctx, `SELECT task_id FROM (`+currentWorkLinks+`) WHERE scope_id=?`, scope)
		if e != nil {
			t.Fatal(e)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				t.Fatal(e)
			}
			got = append(got, id)
		}
		if e = rows.Err(); e != nil || len(got) != 1 || got[0] != want {
			t.Fatalf("active resources: %+v, %v", got, e)
		}
	}
	linked(old.Decisions[0].TaskID)
	next.Activate = true
	if err := s.PublishReconciliationCandidateSet(ctx, next); err != nil {
		t.Fatal(err)
	}
	linked(next.Decisions[0].TaskID)
	old.Activate = true
	if err := s.PublishReconciliationCandidateSet(ctx, old); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale replay reversed engine: %v", err)
	}
	linked(next.Decisions[0].TaskID)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	linked(next.Decisions[0].TaskID)
	old.ActiveFromAlgorithm, old.ActiveFromModel, old.ActiveFromPrompt = next.AlgorithmVersion, next.ModelID, next.PromptVersion
	if err := s.PublishReconciliationCandidateSet(ctx, old); err != nil {
		t.Fatal(err)
	}
	linked(old.Decisions[0].TaskID)
	if err := s.SetAttributionCandidateOverride(ctx, old.ContextID, old.Decisions[0].CandidateID, old.Decisions[0].TaskID); err != nil {
		t.Fatal(err)
	}
	next.ExpectedVersion = 1
	next.ActiveFromAlgorithm, next.ActiveFromModel, next.ActiveFromPrompt = old.AlgorithmVersion, old.ModelID, old.PromptVersion
	if err := s.PublishReconciliationCandidateSet(ctx, next); !errors.Is(err, ErrConflict) {
		t.Fatalf("manual correction was replaced: %v", err)
	}
	linked(old.Decisions[0].TaskID)
}

func TestPreservingManualPublicationStillRejectsOtherCASConflicts(t *testing.T) {
	s, _, source := fixture(t)
	defer s.Close()
	ctx := context.Background()
	b := batch(source)
	b.Observations[0].Role = "user"
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	queue, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(queue) == 0 {
		t.Fatalf("scope: %+v %v", queue, err)
	}
	scope := queue[0].ScopeID
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	set := ReconciliationCandidateSet{ScopeID: scope, EvidenceID: b.Observations[0].ID, AlgorithmVersion: "strategy-d", ModelID: "test", PromptVersion: "session-d", ExpectedVersion: 1, CandidateSetID: s.ScopedID("set", "stale"), ContextID: s.ScopedID("context", "stale"), CaseContextID: s.ScopedID("case", "stale"), InstructionDigest: s.ScopedID("instruction", "stale"), SourceID: source, SourceCursor: cursor, ScopeRevision: 1, SemanticState: "awaiting_task"}
	if n, err := s.PublishReconciliationCandidateSetsPreservingManual(ctx, []ReconciliationCandidateSet{set}); n != 0 || !errors.Is(err, ErrConflict) {
		t.Fatalf("nonmanual conflict suppressed: %d %v", n, err)
	}
	if snapshot, found, err := s.ReadReconciliationCaseSnapshot(ctx, scope, set.EvidenceID, set.AlgorithmVersion, set.ModelID, set.PromptVersion); err != nil || found {
		t.Fatalf("failed transaction changed case: %+v %t %v", snapshot, found, err)
	}
}

func TestStrategyDResourcesSurviveUnrelatedTimeRevisionButNotTaskRemoval(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	b := batch(source)
	b.Observations[0].Role = "user"
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	first := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/1", 100, 200)
	other := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1ME", "https://github.com/org/repo/issues/2", 500, 600)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, first)); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListTimeInvalidations(ctx, 10)
	if err != nil || len(q) == 0 {
		t.Fatal(err)
	}
	scope := q[0].ScopeID
	task := s.ScopedID("clockoli-time-task", scope, first.TaskKind, first.TaskID)
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "first task"}, 0); err != nil {
		t.Fatal(err)
	}
	cursor, _, err := s.Cursor(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	setID := s.ScopedID("set", "strategy-d-time-change")
	contextID := s.ScopedID("context", "strategy-d-time-change")
	d := ReconciliationDecision{ID: s.ScopedID("decision", "strategy-d-time-change"), EvidenceID: b.Observations[0].ID, ContextID: contextID, TaskID: task, CandidateID: s.ScopedID("choice", "strategy-d-time-change"), CandidateSetID: setID, ModelID: "test", PromptVersion: "session-d", AlgorithmVersion: "strategy-d", TaskRevision: 1, ScopeID: scope, ScopeRevision: 1, SourceID: source, SourceCursor: cursor, Category: "semantic", Outcome: "linked", SemanticState: "assigned", Links: []string{task}}
	set := ReconciliationCandidateSet{ScopeID: scope, EvidenceID: d.EvidenceID, AlgorithmVersion: d.AlgorithmVersion, ModelID: d.ModelID, PromptVersion: d.PromptVersion, CandidateSetID: setID, ContextID: contextID, SourceID: source, SourceCursor: cursor, ScopeRevision: 1, SemanticState: "assigned", Decisions: []ReconciliationDecision{d}, Activate: true}
	if err := s.PublishReconciliationCandidateSet(ctx, set); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		samples, err := s.WorkSamples(ctx, scope, 0, 1000)
		if err != nil || len(samples) != want {
			t.Fatalf("live work samples=%d want=%d err=%v", len(samples), want, err)
		}
	}
	check(1)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, first, other)); err != nil {
		t.Fatal(err)
	}
	check(1)
	if err := s.ImportClockoliSnapshot(ctx, importScope(), importSnapshot(clockolitime.Complete, other)); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestSemanticEngineMigrationPreservesExistingDecisions(t *testing.T) {
	s, opts, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TABLE reconciliation_active_engines; ALTER TABLE reconciliation_publications DROP COLUMN case_context_id; ALTER TABLE reconciliation_publications DROP COLUMN instruction_digest; PRAGMA user_version=29`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version, observations int
	if err := reopened.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM observations`).Scan(&observations); err != nil {
		t.Fatal(err)
	}
	if version != schemaVersion || observations != 1 {
		t.Fatalf("upgrade changed existing activity: version %d, observations %d", version, observations)
	}
}
