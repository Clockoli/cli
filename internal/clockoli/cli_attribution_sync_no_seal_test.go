package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestAutomaticSyncDoesNotSealLiveHermes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	db, _ := syntheticLiveHermes(t, home, ".")
	defer db.Close()
	root := filepath.Join(home, "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	sources, err := ai.LocalHermesSQLiteSources(context.Background())
	if err != nil || len(sources) != 1 {
		t.Fatalf("fixture discovery count=%d err=%v", len(sources), err)
	}
	if state, err := automaticHermesState(context.Background(), root, sources, ai.LocalHermesSQLiteSources); err == nil || state != "" {
		t.Fatal("normal sync must defer live Hermes until direct matching is complete")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("normal sync created a whole-database Hermes artifact")
	}
}
