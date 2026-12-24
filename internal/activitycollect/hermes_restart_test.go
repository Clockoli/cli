package activitycollect

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestHermesCrashRecoveryRestartsPrivateGeneration(t *testing.T) {
	s, db, src, _ := hermesFixture(t)
	db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`)
	hermesInsert(t, db, 1, "private-session", "")
	if _, e := CollectHermes(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	for i := 2; i <= 258; i++ {
		hermesInsert(t, db, i, "private-session", "")
	}
	published := hermesCursor(t, s, src)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("injected interruption did not stop")
			}
		}()
		_, _ = collectHermesWithHooks(context.Background(), s, src, ai.StreamLocalHermesSnapshotWithInfo, func() { panic("synthetic interruption") })
	}()
	id := mustHermesID(t, s, src)
	st, ok, e := s.Stage(context.Background(), id)
	if e != nil || !ok || st.EOF || summary(t, s).Observations != 1 {
		t.Fatalf("stage persisted privately %v %v %+v", ok, e, st)
	}
	// A prior EOF flag is not a license to promote a lost WAL read transaction.
	oldStage := st
	out, e := CollectHermes(context.Background(), s, src)
	if e != nil || out.Status != "complete" || out.Observations != 258 || summary(t, s).Observations != 258 {
		t.Fatalf("restarted %+v %v", out, e)
	}
	if e = s.PromoteStage(context.Background(), oldStage); e != activitystore.ErrConflict {
		t.Fatalf("stale stage promoted: %v", e)
	}
	if hermesCursor(t, s, src).Generation != published.Generation+1 {
		t.Fatal("wrong generation")
	}
}
func TestHermesInvalidLateCounterFailsWithoutPublishing(t *testing.T) {
	s, db, src, storage := hermesFixture(t)
	db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`)
	hermesInsert(t, db, 1, "private-session", "")
	if _, e := CollectHermes(context.Background(), s, src); e != nil {
		t.Fatal(e)
	}
	old := hermesCursor(t, s, src)
	for i := 2; i <= 258; i++ {
		hermesInsert(t, db, i, "private-session", "")
	}
	stagedDuringCallback := false
	out, e := collectHermesWithHooks(context.Background(), s, src, func(ctx context.Context, path string, info func(ai.LocalHermesSnapshotInfo) error, messages func([]ai.LocalHermesRow) error, sessions func([]ai.LocalHermesSessionRow) error) error {
		return ai.StreamLocalHermesSnapshotWithInfo(ctx, path, info, messages, func(rows []ai.LocalHermesSessionRow) error {
			st, ok, stageErr := s.Stage(ctx, mustHermesID(t, s, src))
			if stageErr != nil || !ok || st.EOF || summary(t, s).Observations != 1 {
				t.Fatalf("private stage and published rows: %v %v %+v", ok, stageErr, st)
			}
			stagedDuringCallback = true
			rows[0].InputTokens = sql.NullInt64{Int64: -1, Valid: true}
			return sessions(rows)
		})
	}, nil)
	if !stagedDuringCallback || e == nil || out.Status != "partial" || out.ErrorCode != "invalid_data" || out.Observations != 0 || summary(t, s).Observations != 1 || hermesCursor(t, s, src).Generation != old.Generation || strings.Contains(e.Error(), src.Path) {
		t.Fatalf("invalid counter %+v %v", out, e)
	}
	stored, err := sql.Open("sqlite", storage)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	var status, code string
	var count int
	if err := stored.QueryRow(`SELECT status,error_code,error_count FROM scan_outcomes WHERE source_id=?`, mustHermesID(t, s, src)).Scan(&status, &code, &count); err != nil || status != "partial" || code != "invalid_data" || count != 1 {
		t.Fatalf("scan outcome %q %q %d: %v", status, code, count, err)
	}
	if err := stored.QueryRow(`SELECT count(*) FROM stage_observations WHERE source_id=?`, mustHermesID(t, s, src)).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed stage not discarded: %d: %v", count, err)
	}
}
