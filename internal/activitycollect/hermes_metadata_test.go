package activitycollect

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestHermesCallbackMetadataClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		read hermesSnapshotReader
	}{
		{"file-info", func(_ context.Context, _ string, info func(ai.LocalHermesSnapshotInfo) error, _ func([]ai.LocalHermesRow) error, _ func([]ai.LocalHermesSessionRow) error) error {
			return info(ai.LocalHermesSnapshotInfo{SourceSize: -1})
		}},
		{"session-id", func(_ context.Context, _ string, info func(ai.LocalHermesSnapshotInfo) error, _ func([]ai.LocalHermesRow) error, sessions func([]ai.LocalHermesSessionRow) error) error {
			if err := info(ai.LocalHermesSnapshotInfo{SourceSize: 1, SourceIdentity: "private-file"}); err != nil {
				return err
			}
			return sessions([]ai.LocalHermesSessionRow{{ID: ""}})
		}},
		{"timestamp", func(_ context.Context, _ string, info func(ai.LocalHermesSnapshotInfo) error, _ func([]ai.LocalHermesRow) error, sessions func([]ai.LocalHermesSessionRow) error) error {
			if err := info(ai.LocalHermesSnapshotInfo{SourceSize: 1, SourceIdentity: "private-file"}); err != nil {
				return err
			}
			return sessions([]ai.LocalHermesSessionRow{{ID: "private-session", StartedAt: sql.NullFloat64{Float64: -1, Valid: true}}})
		}},
		{"message-id", func(_ context.Context, _ string, info func(ai.LocalHermesSnapshotInfo) error, messages func([]ai.LocalHermesRow) error, _ func([]ai.LocalHermesSessionRow) error) error {
			if err := info(ai.LocalHermesSnapshotInfo{SourceSize: 1, SourceIdentity: "private-file"}); err != nil {
				return err
			}
			return messages([]ai.LocalHermesRow{{ID: -1}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, src, _ := hermesFixture(t)
			out, err := collectHermesWithHooks(context.Background(), s, src, tc.read, nil)
			if err == nil || out.ErrorCode != "invalid_data" || strings.Contains(err.Error(), "private-") {
				t.Fatalf("metadata outcome %+v: %v", out, err)
			}
		})
	}
}
