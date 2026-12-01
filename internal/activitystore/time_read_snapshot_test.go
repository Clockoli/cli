//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"testing"
)

func TestTimeReadSnapshotsDuringManualDecisions(t *testing.T) {
	s, _, observation, _ := matchFixture(t)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		result, err := s.ReconcileTime(ctx, 90, 260, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !result.Partial {
			break
		}
	}
	initial, err := s.ExplainTime(ctx, observation)
	if err != nil || len(initial.Candidates) != 2 {
		t.Fatalf("initial ambiguous pair: %+v %v", initial, err)
	}
	task := initial.Candidates[0].TaskID
	writeErr := make(chan error, 1)
	go func() {
		for i := 0; i < 80; i++ {
			if err := s.DecideTime(ctx, observation, task, "reject"); err != nil {
				writeErr <- err
				return
			}
			if err := s.DecideTime(ctx, observation, task, "unreject"); err != nil {
				writeErr <- err
				return
			}
		}
		writeErr <- nil
	}()
	for i := 0; i < 80; i++ {
		x, err := s.ExplainTime(ctx, observation)
		if err != nil || !(x.Status == "ambiguous" && len(x.Candidates) == 2 || x.Status == "unmatched" && len(x.Candidates) == 1) {
			t.Fatalf("inconsistent explanation snapshot: %s %d %v", x.Status, len(x.Candidates), err)
		}
		r, err := s.TimeReport(ctx, 90, 260)
		if err != nil || len(r.Harnesses) != 1 || r.Harnesses[0].Observations != 7 || r.Harnesses[0].Assigned+r.Harnesses[0].Ambiguous+r.Harnesses[0].Unmatched+r.Harnesses[0].Pending != 7 {
			t.Fatalf("inconsistent aggregate snapshot: %+v %v", r, err)
		}
	}
	if err := <-writeErr; err != nil {
		t.Fatal(err)
	}
}
