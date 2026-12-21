package clockoli

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
)

func TestAutomaticHermesEmptyDiscoveryRechecksBeforePlaceholder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	root := filepath.Join(home, "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	first, err := ai.LocalHermesSQLiteSources(context.Background())
	if err != nil || len(first) != 0 {
		t.Fatalf("initial inventory: %v %v", first, err)
	}
	// A live source appears between the initial inventory and placeholder creation.
	db, _ := syntheticLiveHermes(t, home, ".")
	defer db.Close()
	if _, err := automaticHermesState(context.Background(), root, first, ai.LocalHermesSQLiteSources); err == nil {
		t.Fatal("created live state.db was hidden by an empty placeholder")
	}
	if _, err := os.Lstat(filepath.Join(root, "empty-hermes.sqlite")); !os.IsNotExist(err) {
		t.Fatalf("placeholder created after live source appeared: %v", err)
	}
	if _, err := automaticHermesState(context.Background(), root, first, func(context.Context) ([]ai.LocalActivitySource, error) { return nil, context.Canceled }); err == nil {
		t.Fatal("failed recheck accepted")
	}
}

func TestAutomaticHermesEmptyDiscoveryRejectsCreationDuringPlaceholder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	root := filepath.Join(home, "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	first, err := ai.LocalHermesSQLiteSources(context.Background())
	if err != nil || len(first) != 0 {
		t.Fatalf("initial inventory: %v %v", first, err)
	}
	checks := 0
	discover := func(ctx context.Context) ([]ai.LocalActivitySource, error) {
		checks++
		if checks == 1 {
			db, _ := syntheticLiveHermes(t, home, ".")
			t.Cleanup(func() { _ = db.Close() })
			return nil, nil
		}
		return ai.LocalHermesSQLiteSources(ctx)
	}
	if _, err := automaticHermesState(context.Background(), root, first, discover); err == nil {
		t.Fatal("a live database created after pre-placeholder discovery was hidden")
	}
}

func TestAutomaticHermesRejectsReplacementAfterDiscovery(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	db, live := syntheticLiveHermes(t, home, ".")
	defer db.Close()
	sources, err := ai.LocalHermesSQLiteSources(context.Background())
	if err != nil || len(sources) != 1 {
		t.Fatalf("discovery: %v %v", sources, err)
	}
	encoded, err := json.Marshal(sources[0])
	if err != nil || string(encoded) != `{"harness":"hermes","type":"sqlite"}` {
		t.Fatalf("source leaked transient path or file identity: %q %v", encoded, err)
	}
	root := filepath.Join(home, "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(live, live+".old"); err != nil {
		t.Fatal(err)
	}
	replacement, err := sql.Open("sqlite", live)
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	for _, query := range []string{
		`CREATE TABLE sessions(id TEXT,started_at REAL,ended_at REAL,title TEXT,cwd TEXT,git_repo_root TEXT,git_branch TEXT,parent_session_id TEXT,created_source TEXT)`,
		`CREATE TABLE messages(id INTEGER,session_id TEXT,timestamp REAL,content TEXT,message_uid TEXT,role TEXT,display_kind TEXT,_compressed_summary INTEGER)`,
	} {
		if _, err := replacement.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := automaticSealedHermesState(context.Background(), root, sources); err == nil {
		t.Fatal("replacement of discovered main file was sealed")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("rejected seal artifacts: %v %v", entries, err)
	}
}
