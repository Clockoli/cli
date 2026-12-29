package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestPersistentReadCommandsDoNotInitializeDatabase(t *testing.T) {
	for _, command := range []string{"status", "stats", "diagnose"} {
		t.Run(command, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "nested", "activity.db")
			var out, errOut bytes.Buffer
			if code := Run([]string{command, "--db", path}, &out, &errOut); code != 0 {
				t.Fatalf("read-only %s returned %d", command, code)
			}
			var report struct {
				State string `json:"state"`
			}
			if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "uninitialized" {
				t.Fatalf("read-only %s did not report uninitialized state", command)
			}
			if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
				t.Fatalf("read-only %s created its database directory", command)
			}
			if strings.Contains(errOut.String(), path) {
				t.Fatalf("read-only %s exposed a local path", command)
			}
		})
	}
}

func TestPersistentReadCommandsExposePartialCountsWithoutIdentities(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "activity.sqlite")
	store, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Dir(path), DBPath: path})
	if err != nil {
		t.Fatal(err)
	}
	id := store.ScopedID("source", "synthetic-native-session")
	if err := store.Apply(context.Background(), activitystore.Batch{
		Source: activitystore.Source{
			ID: id, Harness: "codex", Type: "jsonl",
			CursorState: activitystore.CursorState{Fingerprint: store.ScopedID("fingerprint", "synthetic"), Status: "partial"},
		},
		Outcome: activitystore.ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "parse"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"status", "stats", "diagnose"} {
		t.Run(command, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := Run([]string{command, "--db", path}, &out, &errOut); code != 0 {
				t.Fatalf("read command returned %d: %s", code, errOut.String())
			}
			var report struct {
				State   string                `json:"state"`
				Summary activitystore.Summary `json:"summary"`
			}
			if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "partial" || report.Summary.Complete || !report.Summary.Partial || report.Summary.Sources != 1 || len(report.Summary.Outcomes) != 1 || report.Summary.Outcomes[0].ErrorCount != 1 {
				t.Fatal("partial summary was not reported accurately", err)
			}
			if bytes.Contains(out.Bytes(), []byte(id)) || bytes.Contains(out.Bytes(), []byte(path)) || bytes.Contains(out.Bytes(), []byte("synthetic-native-session")) || bytes.Contains(errOut.Bytes(), []byte(path)) {
				t.Fatal("private source metadata leaked from read command")
			}
		})
	}
}

func TestPersistentCommandsValidateBeforeCreatingDatabase(t *testing.T) {
	for _, args := range [][]string{
		{"collect", "--harness", "unknown"},
		{"backfill"},
	} {
		t.Run(args[0], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "nested", "activity.db")
			args = append(args, "--db", path)
			var out, errOut bytes.Buffer
			if code := Run(args, &out, &errOut); code != 2 {
				t.Fatalf("invalid %s returned %d instead of 2", args[0], code)
			}
			if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
				t.Fatalf("invalid %s created its database directory", args[0])
			}
			if strings.Contains(errOut.String(), path) {
				t.Fatalf("invalid %s exposed a local path", args[0])
			}
		})
	}
}
