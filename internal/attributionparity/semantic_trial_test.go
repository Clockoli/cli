//go:build clockoli_real_eval

package attributionparity

import (
	"os"
	"testing"
)

// TestTrialRetrieval exports the unchanged pre-preflight ranking for an
// explicit local snapshot. Opaque task keys may also identify description
// nodes without a tracker URL. There is no provider or publication step.
func TestTrialRetrieval(t *testing.T) {
	root := os.Getenv("TRIAL_INPUT")
	if root == "" {
		t.Skip("requires isolated snapshot")
	}
	out := os.Getenv("TRIAL_OUTPUT")
	if out == "" {
		t.Fatal("missing output path")
	}
	db, err := openDB(root + "/activity.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ranked, err := retrieve(db, Inputs{ActivityDB: root + "/activity.sqlite", Manifest: root + "/manifest.json", Graph: root + "/graph.json", CohortStartUTC: os.Getenv("TRIAL_START"), CutoffUTC: os.Getenv("TRIAL_END")})
	if err != nil {
		t.Fatal(err)
	}
	if err = writeJSON(out, ranked); err != nil {
		t.Fatal(err)
	}
}
