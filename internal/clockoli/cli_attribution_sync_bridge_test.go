package clockoli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestAutomaticSyncScopeRejectsIncompleteAndAmbiguousTransport(t *testing.T) {
	start := time.Date(2026, 8, 26, 9, 0, 0, 0, time.UTC)
	snapshot := clockolitime.TransportSnapshot{Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{{ActorKind: "human", ActorID: "github:123", URL: "https://github.com/acme/foo/issues/123", StartUTC: start, EndUTC: start.Add(time.Hour)}}}, Repository: clockolitime.RepositoryScope{ID: 42, Branch: "clockoli/users/7", StorageLogin: "tester"}, Actors: []clockolitime.TransportActor{{Kind: "human", ID: "github:123", Name: "tester"}}}
	if _, err := automaticSyncScope(snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Actors = append(snapshot.Actors, clockolitime.TransportActor{Kind: "human", ID: "github:456", Name: "tester"})
	if _, err := automaticSyncScope(snapshot); err == nil {
		t.Fatal("multiple actors accepted")
	}
	snapshot.Actors = snapshot.Actors[:1]
	snapshot.Snapshot.Completeness = clockolitime.Partial
	if _, err := automaticSyncScope(snapshot); err == nil {
		t.Fatal("partial transport accepted")
	}
	snapshot.Snapshot.Completeness = clockolitime.Complete
	snapshot.Snapshot.Records[0].ActorID = "github:456"
	if _, err := automaticSyncScope(snapshot); err == nil {
		t.Fatal("mismatched actor accepted")
	}
}

func TestSyncMissingBridgeDoesNotInvokeProvider(t *testing.T) {
	previous := attributionBridgeWait
	attributionBridgeWait = 40 * time.Millisecond
	defer func() { attributionBridgeWait = previous }()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	codexHome := filepath.Join(home, "codex")
	t.Setenv("CODEX_HOME", codexHome)
	if err := os.MkdirAll(filepath.Join(codexHome, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	journal := `{"type":"session_meta","timestamp":"2026-11-20T00:00:00Z","payload":{"id":"synthetic","source":"cli"}}` + "\n" + `{"type":"response_item","timestamp":"2026-11-20T00:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"synthetic work"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(codexHome, "sessions", "synthetic.jsonl"), []byte(journal), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "absent-claude"))
	t.Setenv("HERMES_HOME", filepath.Join(home, "absent-hermes"))
	t.Setenv("OPENCODE_HOME", filepath.Join(home, "absent-opencode"))
	marker := filepath.Join(home, "calls")
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(bin, "codex")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf x >> \""+marker+"\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out, diag bytes.Buffer

	if code := Run([]string{"attribution", "sync", "--consent-history"}, &out, &diag); code != 1 || !strings.Contains(out.String(), `"reason":"time_snapshot_unavailable"`) {
		t.Fatalf("code=%d out=%q diag=%q", code, out.String(), diag.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("missing bridge invoked provider")
	}
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "clockoli", "bridge", "request.json")); err != nil {
		t.Fatalf("bridge request not persisted: %v", err)
	}
}

func TestAttributionBridgeWaitAllowsWorkerAlarmAndSnapshot(t *testing.T) {
	if attributionBridgeWait < 2*time.Minute {
		t.Fatal("bridge deadline cannot cover a worker alarm and full time snapshot")
	}
}
