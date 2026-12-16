package clockoli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestHermesCollectCLIHardlinkedMainsDoNotReconcileMissing(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	hermes := filepath.Join(root, "hermes")
	t.Setenv("HERMES_HOME", hermes)
	native, main := hermesCLISource(t, hermes, ".")
	store := hermesCLIStore(t, root)
	first := hermesCLIRun(t, store)
	if first.State != "complete" || first.Summary == nil || first.Summary.Observations != 1 {
		t.Fatal("initial collection did not record observation")
	}
	if err := native.Close(); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(hermes, "profiles", "private-secret", "state.db")
	if err := os.MkdirAll(filepath.Dir(profile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(main, profile); err != nil {
		if errors.Is(err, errors.ErrUnsupported) {
			t.Skipf("filesystem does not support hard links: %v", err)
		}
		t.Fatal(err)
	}
	for path, content := range map[string]string{main + "-wal": "root WAL", profile + "-wal": "profile WAL"} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	failed := hermesCLIRun(t, store)
	if failed.State != "partial" || failed.Harnesses[0].ErrorCode != "discovery" || failed.Harnesses[0].Missing != 0 || failed.Harnesses[0].Sources != 0 || failed.Summary == nil || failed.Summary.Observations != 1 || failed.Summary.Outcomes[0].Status != "complete" {
		t.Fatalf("hardlink discovery: state=%s code=%s sources=%d missing=%d observations=%d partial=%t outcome=%s", failed.State, failed.Harnesses[0].ErrorCode, failed.Harnesses[0].Sources, failed.Harnesses[0].Missing, failed.Summary.Observations, failed.Summary.Partial, failed.Summary.Outcomes[0].Status)
	}
}
