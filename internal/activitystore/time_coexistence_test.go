//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestMVPAndPhaseTimeCoexistence(t *testing.T) {
	for _, order := range []string{"mvp-first", "phase-first"} {
		t.Run(order, func(t *testing.T) {
			s, _, source := fixture(t)
			ctx := context.Background()
			if err := s.Apply(ctx, batch(source)); err != nil {
				t.Fatal(err)
			}
			scope := importScope()
			mvp := timeInput("mvp", 100, 200)
			phase := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/2", 100, 200)
			importMVP := func() {
				t.Helper()
				if _, err := s.ImportTime(ctx, scope.Destination, scope.ActorKind, scope.ActorID, []TimeEntryInput{mvp}, true); err != nil {
					t.Fatal(err)
				}
			}
			importPhase := func() {
				t.Helper()
				if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, phase)); err != nil {
					t.Fatal(err)
				}
			}
			if order == "mvp-first" {
				importMVP()
			} else {
				importPhase()
			}
			if _, err := s.ReconcileTime(ctx, 100, 200, 32); err != nil {
				t.Fatal(err)
			}
			if order == "mvp-first" {
				importPhase()
			} else {
				importMVP()
			}
			result, err := s.ReconcileTime(ctx, 100, 200, 32)
			if err != nil {
				t.Fatal(err)
			}
			var status string
			var candidates int
			if err := s.db.QueryRow(`SELECT status FROM time_assignments WHERE obs_id=?`, batch(source).Observations[0].ID).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if err := s.db.QueryRow(`SELECT count(*) FROM time_candidates WHERE obs_id=?`, batch(source).Observations[0].ID).Scan(&candidates); err != nil {
				t.Fatal(err)
			}
			report, err := s.TimeReport(ctx, 100, 200)
			if err != nil {
				t.Fatal(err)
			}
			if status != "unmatched" || candidates != 1 || report.HumanTimeMS != 100 || report.ScopeCount != 1 || result.Remaining != 0 {
				t.Fatalf("status=%s candidates=%d human=%d scopes=%d processed=%d remaining=%d", status, candidates, report.HumanTimeMS, report.ScopeCount, result.Processed, result.Remaining)
			}
			// Phase4A reconciliation must still see its own time row.
			phaseScope := s.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
			var phaseCount int
			if err := s.db.QueryRow(`SELECT count(*) FROM time_entries WHERE scope_id=?`, phaseScope).Scan(&phaseCount); err != nil || phaseCount != 1 {
				t.Fatalf("phase row=%d %v", phaseCount, err)
			}
			intervals, err := s.ReconciliationIntervals(ctx, phaseScope, 125, 10)
			if err != nil || len(intervals) != 1 || intervals[0].StartMS != 100 || intervals[0].EndMS != 200 {
				t.Fatalf("Phase4A interval reader: %+v %v", intervals, err)
			}
			if _, err := s.ImportTime(ctx, scope.Destination, scope.ActorKind, scope.ActorID, nil, true); err != nil {
				t.Fatal(err)
			}
			report, err = s.TimeReport(ctx, 100, 200)
			if err != nil {
				t.Fatal(err)
			}
			if report.HumanTimeMS != 0 || report.ScopeCount != 1 {
				t.Fatalf("MVP deletion should leave phase row intact: %+v", report)
			}
		})
	}
}

func TestPhaseOnlyTimeDoesNotEnterMVP(t *testing.T) {
	s, _, source := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(source)); err != nil {
		t.Fatal(err)
	}
	scope := importScope()
	record := importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/2", 100, 200)
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, record)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileTime(ctx, 100, 200, 10); err != nil {
		t.Fatal(err)
	}
	report, err := s.TimeReport(ctx, 100, 200)
	if err != nil || report.HumanTimeMS != 0 || report.ScopeCount != 0 || timeCount(t, s, "time_candidates") != 0 {
		t.Fatalf("Phase-only polluted MVP: %+v %v", report, err)
	}
	phaseScope := s.ScopedID("clockoli-time-scope", scope.Destination, scope.StorageLogin, scope.ActorKind, scope.ActorID)
	if err := s.DecideTime(ctx, batch(source).Observations[0].ID, s.keyedEntry(phaseScope, record).task, "confirm"); err == nil {
		t.Fatal("MVP manual confirmation accepted Phase-only task")
	}
}

func TestV13EmptyPartialPhaseScopeReclassifiedOnReplay(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	scope := importScope()
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Partial)); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE time_scopes DROP COLUMN projection`, `PRAGMA user_version=13`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Partial)); err != nil {
		t.Fatal(err)
	}
	report, err := reopened.TimeReport(ctx, 100, 200)
	if err != nil || report.ScopeCount != 0 || report.HumanTimeMS != 0 {
		t.Fatalf("replayed empty Phase scope leaked into MVP: %+v %v", report, err)
	}
}

func TestExistingV13MixedTimeScopesUpgrade(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	mvp := timeInput("mvp", 100, 200)
	if _, err := s.ImportTime(ctx, "destination", "human", "actor", []TimeEntryInput{mvp}, true); err != nil {
		t.Fatal(err)
	}
	scope := importScope()
	if err := s.ImportClockoliSnapshot(ctx, scope, importSnapshot(clockolitime.Complete, importRecord("01K3X7Q8N8F4J7R2JQZ5AKP1MD", "https://github.com/org/repo/issues/2", 100, 200))); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE time_scopes DROP COLUMN projection`, `PRAGMA user_version=13`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var mvpCount, phaseCount int
	if err := reopened.db.QueryRow(`SELECT count(*) FROM time_scopes WHERE projection='mvp'`).Scan(&mvpCount); err != nil {
		t.Fatal(err)
	}
	if err := reopened.db.QueryRow(`SELECT count(*) FROM time_scopes WHERE projection='phase4a'`).Scan(&phaseCount); err != nil {
		t.Fatal(err)
	}
	report, err := reopened.TimeReport(ctx, 100, 200)
	if err != nil || mvpCount != 1 || phaseCount != 1 || report.HumanTimeMS != 100 {
		t.Fatalf("v13 provenance: mvp=%d phase=%d report=%+v err=%v", mvpCount, phaseCount, report, err)
	}
}

// Readers select by writer provenance, not incidental metadata fields.
func TestMVPTimeProvenanceIgnoresSupplementalFields(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	if _, err := s.ImportTime(ctx, "destination", "human", "actor", []TimeEntryInput{timeInput("mvp", 100, 200)}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE time_entries SET task_kind_id='supplemental',url_id='supplemental'`); err != nil {
		t.Fatal(err)
	}
	report, err := s.TimeReport(ctx, 100, 200)
	if err != nil || report.HumanTimeMS != 100 || report.ScopeCount != 1 {
		t.Fatalf("MVP metadata must not erase time: %+v %v", report, err)
	}
}
