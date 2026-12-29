package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestCollectHermesKeepsVerifiedSealButMarksMissingRealSource(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS Hermes discovery")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "absent-claude"))
	t.Setenv("OPENCODE_HOME", filepath.Join(home, "absent-opencode"))
	hermesHome := filepath.Join(home, "hermes")
	t.Setenv("HERMES_HOME", hermesHome)
	live, path := syntheticLiveHermes(t, hermesHome, ".")
	defer live.Close()
	if _, e := live.Exec(`ALTER TABLE sessions ADD COLUMN last_activity_at REAL;
    CREATE INDEX idx_sessions_effective_activity ON sessions(COALESCE(last_activity_at,started_at));
    CREATE INDEX idx_messages_session ON messages(session_id,timestamp)`); e != nil {
		t.Fatal(e)
	}
	consent, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(consent), 0700); err != nil {
		t.Fatal(err)
	}
	sources, err := ai.LocalHermesSQLiteSources(context.Background())
	if err != nil || len(sources) != 1 {
		t.Fatal("live Hermes discovery failed")
	}
	seal, err := automaticSealedHermesState(context.Background(), filepath.Dir(consent), sources)
	if err != nil {
		t.Fatal(err)
	}
	collect := func() collectionReport {
		t.Helper()
		var out, diag bytes.Buffer
		if code := runPersistentCollect([]string{"collect", "--harness", "hermes"}, &out, &diag); code != 0 {
			t.Fatalf("collect code=%d diag=%q", code, diag.String())
		}
		var report collectionReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	if initial := collect(); initial.Harnesses[0].Missing != 0 {
		t.Fatal("initial collection marked live source missing")
	}
	store, err := activitystore.OpenExistingWritable(context.Background(), activitystore.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := activitycollect.CollectHermes(context.Background(), store, ai.LocalActivitySource{Harness: "hermes", Type: "sqlite", Path: seal}); err != nil || out.Status != "complete" {
		t.Fatalf("sealed collection: %+v %v", out, err)
	}
	sealedID, err := store.SourceID("hermes", "sqlite", seal)
	if err != nil {
		t.Fatal(err)
	}
	liveID, err := store.SourceID("hermes", "sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if stable := collect(); stable.Harnesses[0].Missing != 0 || stable.Summary.Partial {
		t.Fatalf("verified seal lost: %+v", stable)
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	missing := collect()
	if missing.Harnesses[0].Missing != 1 || !missing.Summary.Partial {
		t.Fatalf("missing real source not reported: %+v", missing)
	}
	if gap := attributionSyncMatchingGap(missing); gap != "collection_incomplete" {
		t.Fatalf("sync did not fail closed on missing real source: %q", gap)
	}
	store, err = activitystore.OpenExistingWritable(context.Background(), activitystore.Options{})
	if err != nil {
		t.Fatal(err)
	}
	sealedCursor, sealedExists, err := store.Cursor(context.Background(), sealedID)
	if err != nil || !sealedExists || sealedCursor.Status != "complete" {
		t.Fatal("verified seal was marked missing")
	}
	liveCursor, liveExists, err := store.Cursor(context.Background(), liveID)
	if err != nil || !liveExists || liveCursor.Status != "missing" {
		t.Fatal("real source disappearance was ignored")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(seal, 0644); err != nil {
		t.Fatal(err)
	}
	unsafe := collect()
	if unsafe.State != "partial" || unsafe.Harnesses[0].ErrorCode != "io" {
		t.Fatalf("unsafe generated seal accepted: %+v", unsafe)
	}
}
