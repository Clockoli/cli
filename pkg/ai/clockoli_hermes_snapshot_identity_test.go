//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStreamLocalHermesSnapshotRejectsABASQLiteOpen(t *testing.T) {
	_, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)",
		"INSERT INTO messages VALUES (1,'a','user',1795626000)")
	_, other := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)")
	savedA := filepath.Join(t.TempDir(), "saved-a")
	savedB := filepath.Join(t.TempDir(), "saved-b")
	if err := os.Link(other, savedB); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := os.Stat(savedA); err == nil {
			_ = os.Rename(savedA, path)
		}
	}()
	err := streamLocalHermesSnapshot(context.Background(), path,
		func([]LocalHermesRow) error { t.Fatal("row escaped from wrong physical main file"); return nil }, nil,
		func() {
			if err := os.Rename(path, savedA); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(savedB, path); err != nil {
				t.Fatal(err)
			}
		}, func() {
			if err := os.Rename(path, savedB); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(savedA, path); err != nil {
				t.Fatal(err)
			}
		})
	if err == nil {
		t.Fatal("A to B to A opened-file swap accepted")
	}
}

func TestStreamLocalHermesSnapshotRejectsOversizedPageAndChangedPath(t *testing.T) {
	db, path := hermesPageTestDB(t, "CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE TABLE sessions (id TEXT PRIMARY KEY)")
	if _, err := db.Exec("INSERT INTO messages VALUES (1,?,'user',1795626000)", strings.Repeat("x", localHermesMaxFieldBytes+1)); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := StreamLocalHermesSnapshot(context.Background(), path, func([]LocalHermesRow) error { called = true; return nil }, nil); err == nil || called {
		t.Fatalf("oversized metadata: err=%v callback=%t", err, called)
	}
	if _, err := db.Exec("UPDATE messages SET session_id='a'"); err != nil {
		t.Fatal(err)
	}
	err := StreamLocalHermesSnapshot(context.Background(), path, func([]LocalHermesRow) error {
		return os.Rename(path, path+".moved")
	}, nil)
	if err == nil {
		t.Fatal("removed path accepted")
	}
	if renameErr := os.Rename(path+".moved", path); renameErr != nil {
		t.Fatal(renameErr)
	}
}
