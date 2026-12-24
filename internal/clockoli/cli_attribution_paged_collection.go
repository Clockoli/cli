package clockoli

import (
	"context"

	"github.com/Clockoli/cli/internal/activitystore"
)

// A bounded collection page must advance the published or private staged
// cursor; a retry that cannot make progress is partial, never complete.
func reconciliationCollectionOffset(ctx context.Context, s *activitystore.Store, sourceID string) (int64, error) {
	stage, staged, err := s.Stage(ctx, sourceID)
	if err != nil {
		return 0, err
	}
	if staged {
		return stage.Cursor.Offset, nil
	}
	cursor, exists, err := s.Cursor(ctx, sourceID)
	if err != nil {
		return 0, err
	}
	if exists {
		return cursor.Offset, nil
	}
	return 0, nil
}
