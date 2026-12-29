package activitycollect

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestHermesUpstreamCorruptionInvalidatesStageWithoutReplacingPublishedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, update string
	}{
		{"negative counter", `UPDATE sessions SET input_tokens=-1 WHERE id='private-session'`},
		{"invalid timestamp", `UPDATE messages SET timestamp='bad private timestamp' WHERE id=258`},
		{"oversized metadata", `UPDATE messages SET message_uid=? WHERE id=258`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db, src, storage := hermesFixture(t)
			if _, err := db.Exec(`INSERT INTO sessions(id,input_tokens) VALUES('private-session', 7)`); err != nil {
				t.Fatal(err)
			}
			hermesInsert(t, db, 1, "private-session", "")
			if out, err := CollectHermes(context.Background(), s, src); err != nil || out.Status != "complete" {
				t.Fatalf("baseline: %+v %v", out, err)
			}
			prior, evidence := hermesCursor(t, s, src), summary(t, s)
			for i := 2; i <= 258; i++ {
				hermesInsert(t, db, i, "private-session", "")
			}
			var err error
			if tc.name == "oversized metadata" {
				_, err = db.Exec(tc.update, strings.Repeat("private-uid", 7000))
			} else {
				_, err = db.Exec(tc.update)
			}
			if err != nil {
				t.Fatal(err)
			}
			out, err := CollectHermes(context.Background(), s, src)
			if err == nil || out.Status != "partial" || out.ErrorCode != "invalid_data" {
				t.Fatalf("corruption outcome: %+v %v", out, err)
			}
			if strings.Contains(err.Error(), src.Path) || strings.Contains(err.Error(), "private-session") || strings.Contains(err.Error(), "private-uid") {
				t.Fatalf("source details leaked: %v", err)
			}
			after := hermesCursor(t, s, src)
			if after.Generation != prior.Generation || after.Offset != prior.Offset || after.SourceSize != prior.SourceSize || after.SourceIdentity != prior.SourceIdentity || after.Fingerprint != prior.Fingerprint || after.Status != "partial" {
				t.Fatalf("published cursor changed: before=%+v after=%+v", prior, after)
			}
			if got := summary(t, s); got.Observations != evidence.Observations || got.Sessions != evidence.Sessions || got.UsageEvents != evidence.UsageEvents {
				t.Fatalf("published evidence changed: before=%+v after=%+v", evidence, got)
			}
			id, _ := s.SourceID("hermes", "sqlite", src.Path)
			if _, ok, err := s.Stage(context.Background(), id); err != nil || ok {
				t.Fatalf("private stage retained: %t %v", ok, err)
			}
			stored, err := sql.Open("sqlite", storage)
			if err != nil {
				t.Fatal(err)
			}
			defer stored.Close()
			var status, code string
			var count int
			if err := stored.QueryRow(`SELECT status,error_code,error_count FROM scan_outcomes WHERE source_id=?`, id).Scan(&status, &code, &count); err != nil || status != "partial" || code != "invalid_data" || count != 1 {
				t.Fatalf("persisted outcome: %q %q %d %v", status, code, count, err)
			}
		})
	}
}

func TestHermesSnapshotCallbackErrorRemainsIO(t *testing.T) {
	s, db, src, storage := hermesFixture(t)
	db.Exec(`INSERT INTO sessions(id) VALUES('private-session')`)
	hermesInsert(t, db, 1, "private-session", "")
	if _, err := CollectHermes(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	out, err := collectHermesWithHooks(context.Background(), s, src, func(ctx context.Context, path string, info func(ai.LocalHermesSnapshotInfo) error, messages func([]ai.LocalHermesRow) error, sessions func([]ai.LocalHermesSessionRow) error) error {
		return ai.StreamLocalHermesSnapshotWithInfo(ctx, path, info, func(rows []ai.LocalHermesRow) error {
			return sql.ErrConnDone
		}, sessions)
	}, nil)
	if err == nil || out.Status != "partial" || out.ErrorCode != "io" {
		t.Fatalf("callback classified as data: %+v %v", out, err)
	}
	stored, err := sql.Open("sqlite", storage)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	id, _ := s.SourceID("hermes", "sqlite", src.Path)
	var code string
	if err := stored.QueryRow(`SELECT error_code FROM scan_outcomes WHERE source_id=?`, id).Scan(&code); err != nil || code != "io" {
		t.Fatalf("persisted callback outcome: %q %v", code, err)
	}
}
