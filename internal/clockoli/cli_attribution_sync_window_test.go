package clockoli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestAutomaticActivityWindowInitialCatchupAndBackfill(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	first, err := automaticActivityWindow(root, now, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC); !first.Start.Equal(want) {
		t.Fatalf("initial start %v, want %v", first.Start, want)
	}
	if !first.End.Equal(time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("initial end %v", first.End)
	}
	later, err := automaticActivityWindow(root, now.AddDate(0, 0, 31), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !later.Start.Equal(first.Start) || !later.End.Equal(time.Date(2027, 1, 11, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("downtime lost durable scope: %+v", later)
	}
	backfill, err := automaticActivityWindow(root, now, "2026-01-02", "2026-01-05")
	if err != nil {
		t.Fatal(err)
	}
	if !backfill.Start.Equal(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) || !backfill.End.Equal(time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("backfill exclusive end: %+v", backfill)
	}
	replay, err := automaticActivityWindow(root, now, "", "")
	if err != nil || !replay.Start.Equal(first.Start) {
		t.Fatalf("backfill changed rolling anchor: %+v %v", replay, err)
	}
}

func TestAutomaticScopeUsesActivityWindowNotTaskDate(t *testing.T) {
	old := time.Date(2020, 1, 1, 10, 0, 0, 0, time.UTC)
	window := activityWindow{time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)}
	snapshot := clockolitime.TransportSnapshot{Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{{ActorKind: "human", ActorID: "github:123", URL: "https://github.com/acme/foo/issues/123", StartUTC: old, EndUTC: old.Add(time.Hour)}}}, Repository: clockolitime.RepositoryScope{ID: 42, Branch: "clockoli/users/7", StorageLogin: "tester"}, Actors: []clockolitime.TransportActor{{Kind: "human", ID: "github:123", Name: "tester"}}}
	got, err := automaticSyncScopeForWindow(snapshot, window)
	if err != nil {
		t.Fatalf("old task excluded: %v", err)
	}
	if got.prepare.CohortStartUTC != "2026-12-03T00:00:00.000Z" || got.prepare.CutoffUTC != "2026-12-11T00:00:00.000Z" {
		t.Fatalf("task date narrowed activity: %+v", got.prepare)
	}
}

func TestSyncBackfillRequiresRangeAndFailsClosedWithoutScopedCollectors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	var out, diag bytes.Buffer
	if code := Run([]string{"attribution", "sync", "--help"}, &out, &diag); code != 0 || !bytes.Contains(out.Bytes(), []byte("backfill is not yet available")) {
		t.Fatalf("backfill help promised unavailable operation: %d %q", code, out.String())
	}
	out.Reset()
	if code := Run([]string{"attribution", "sync", "--backfill", "2026-01-01"}, &out, &diag); code != 2 {
		t.Fatalf("single-date range: %d", code)
	}
	out.Reset()
	diag.Reset()
	if code := Run([]string{"attribution", "sync", "--backfill", "2026-01-01..2026-01-02"}, &out, &diag); code != 0 || !bytes.Contains(out.Bytes(), []byte("consent_required")) {
		t.Fatalf("backfill bypassed consent: %d %q", code, out.String())
	}
	out.Reset()
	diag.Reset()
	if code := Run([]string{"attribution", "sync", "--consent-history", "--backfill", "2026-01-01..2026-01-02"}, &out, &diag); code != 1 || !bytes.Contains(out.Bytes(), []byte("backfill_collector_unavailable")) {
		t.Fatalf("backfill silently ran full collector: %d %q", code, out.String())
	}
	consent, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(consent), activityWindowFile)); !os.IsNotExist(err) {
		t.Fatalf("backfill changed initial scope: %v", err)
	}
}

func TestAutomaticActivityWindowRejectsInvalidAndUnsafeState(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	for _, dates := range [][2]string{{"2026-01-01", ""}, {"", "2026-01-02"}, {"2026-02-30", "2026-03-01"}, {"2026-03-02", "2026-03-01"}, {"2026-01-01T00:00:00Z", "2026-01-02"}, {"2026-01-01", "2026-12-11"}} {
		if _, err := automaticActivityWindow(root, now, dates[0], dates[1]); err == nil {
			t.Fatalf("accepted invalid range %q", dates)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "initial-activity-window-utc"), []byte("2020-01-01\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := automaticActivityWindow(root, now, "", ""); err == nil {
		t.Fatal("unsafe anchor accepted")
	}
}
