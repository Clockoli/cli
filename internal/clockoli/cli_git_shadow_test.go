package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockoligit"
	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestGitShadowUsesStrategyDCatalogWithoutWritingLedger(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "activity.sqlite")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)
	record := func(id, url string, offset time.Duration) clockolitime.Record {
		start := end.Add(offset)
		return clockolitime.Record{ID: id, ActorKind: "human", ActorID: "github:42", TaskKind: "github_issue",
			TaskID: "url:" + url, URL: url, Title: "Example", StartUTC: start, EndUTC: start.Add(time.Minute),
			KnownMS: start.Add(time.Minute).UnixMilli()}
	}
	shared := record("shared", "https://github.com/fixture/work/issues/1", -time.Hour)
	older := record("older", "https://github.com/fixture/work/issues/2", -8*24*time.Hour)
	recent := record("recent", older.URL, -5*time.Hour)
	latestEdit := record("edit", "https://github.com/fixture/work/issues/3", -2*time.Hour)
	preEdit := latestEdit
	latestEdit.KnownMS = end.Add(time.Hour).UnixMilli()
	bridge := clockolitime.TransportSnapshot{Repository: clockolitime.RepositoryScope{ID: 97, Branch: "clockoli/users/42", StorageLogin: "fixture"},
		Actors:   []clockolitime.TransportActor{{Kind: "human", ID: "github:42", Name: "fixture"}},
		Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{shared, older, preEdit}},
	}
	git := clockoligit.ShadowSnapshot{Records: []clockolitime.Record{shared, recent, latestEdit}}
	result := compareShadowCandidates(ctx, root, bridge, git, end)
	if result.State != "compared_shared_strategy_d_catalog" || result.Both != 1 || result.GitOnly != 1 || result.BridgeOnly != 1 ||
		result.GitOnlyReasons["no_completed_interval_in_window"] != 1 ||
		result.BridgeOnlyReasons["record_version_known_after_cutoff"] != 1 {
		t.Fatalf("unexpected comparison %+v", result)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("candidate comparison changed the ledger: %v", err)
	}
}
