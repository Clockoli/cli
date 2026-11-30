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
	blocked := false
	rows := 0
	err := streamLocalHermesSnapshot(context.Background(), path,
		func(page []LocalHermesRow) error {
			if !blocked {
				t.Fatal("row escaped from wrong physical main file")
			}
			rows += len(page)
			return nil
		}, nil,
		func() {
			if err := os.Rename(path, savedA); err != nil {
				blocked = windowsLockedRename(t, err)
				if !blocked {
					t.Fatal(err)
				}
				return
			}
			if err := os.Rename(savedB, path); err != nil {
				t.Fatal(err)
			}
		}, func() {
			if blocked {
				return
			}
			if err := os.Rename(path, savedB); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(savedA, path); err != nil {
				t.Fatal(err)
			}
		})
	if blocked {
		if err != nil || rows != 1 {
			t.Fatalf("locked Hermes file changed snapshot: rows=%d err=%v", rows, err)
		}
		return
	}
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
	blocked := false
	err := StreamLocalHermesSnapshot(context.Background(), path, func([]LocalHermesRow) error {
		renameErr := os.Rename(path, path+".moved")
		if renameErr != nil {
			blocked = windowsLockedRename(t, renameErr)
		}
		return renameErr
	}, nil)
	if err == nil {
		t.Fatal("removed path accepted")
	}
	if blocked {
		if _, statErr := os.Stat(path); statErr != nil {
			t.Fatalf("locked path disappeared: %v", statErr)
		}
		return
	}
	if renameErr := os.Rename(path+".moved", path); renameErr != nil {
		t.Fatal(renameErr)
	}
}
