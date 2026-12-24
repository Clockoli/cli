//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestStreamLocalHermesSnapshotManyPagesAndExcludedIDs(t *testing.T) {
	for _, invalid := range []struct {
		name string
		id   int
	}{
		{"before first page", 0},
		{"after last page", -1},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			db, path := hermesPageTestDB(t,
				"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
				"CREATE TABLE sessions (id TEXT PRIMARY KEY)")
			const pages = 257
			if _, err := db.Exec(fmt.Sprintf("WITH RECURSIVE ids(id) AS (SELECT 1 UNION ALL SELECT id+1 FROM ids WHERE id<%d) INSERT INTO messages SELECT id,'s','user',1795626000 FROM ids", pages*localHermesMaxPageSize)); err != nil {
				t.Fatal(err)
			}
			count := 0
			if err := StreamLocalHermesSnapshot(context.Background(), path, func(rows []LocalHermesRow) error {
				count += len(rows)
				return nil
			}, nil); err != nil || count != pages*localHermesMaxPageSize {
				t.Fatalf("full snapshot rows=%d err=%v", count, err)
			}
			tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			checks, pagesSeen := 0, 0
			err = localHermesSnapshotMessagePages(context.Background(), tx, func(rows []LocalHermesRow) error {
				pagesSeen++
				return nil
			}, func(ctx context.Context, tx *sql.Tx) error {
				checks++
				return localHermesValidateMessageIDs(ctx, tx)
			}, nil)
			if err != nil || checks != 1 || pagesSeen != pages {
				t.Fatalf("pinned preflight: checks=%d pages=%d err=%v", checks, pagesSeen, err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			for _, rowID := range []int{1, pages * localHermesMaxPageSize} {
				if _, err := db.Exec("UPDATE messages SET timestamp=NULL WHERE id=?", rowID); err != nil {
					t.Fatal(err)
				}
				count = 0
				err := StreamLocalHermesSnapshot(context.Background(), path, func(rows []LocalHermesRow) error {
					count += len(rows)
					return nil
				}, nil)
				want := 0
				if rowID != 1 {
					want = (pages - 1) * localHermesMaxPageSize
				}
				if err == nil || count != want {
					t.Fatalf("malformed page row %d: emitted=%d want=%d err=%v", rowID, count, want, err)
				}
				if _, err := db.Exec("UPDATE messages SET timestamp=1795626000 WHERE id=?", rowID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec("INSERT INTO messages VALUES (?,'s','user',1795626000)", invalid.id); err != nil {
				t.Fatal(err)
			}
			count = 0
			err = StreamLocalHermesSnapshot(context.Background(), path, func(rows []LocalHermesRow) error { count += len(rows); return nil }, nil)
			if err == nil || count != 0 {
				t.Fatalf("excluded ID accepted: rows=%d err=%v", count, err)
			}
		})
	}
}

func TestStreamLocalHermesSnapshotPinnedWALAndResweep(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, input_tokens INTEGER)",
		"INSERT INTO sessions VALUES ('a',NULL),('b',2)")
	for id := 1; id <= 257; id++ {
		if _, err := db.Exec("INSERT INTO messages VALUES (?,'a','user',1795626000)", id); err != nil {
			t.Fatal(err)
		}
	}
	var first []LocalHermesRow
	var sessions []LocalHermesSessionRow
	err := StreamLocalHermesSnapshot(context.Background(), path, func(page []LocalHermesRow) error {
		first = append(first, page...)
		if len(first) == 256 {
			if _, err := db.Exec("UPDATE messages SET role='tool' WHERE id=1"); err != nil {
				return err
			}
			if _, err := db.Exec("UPDATE sessions SET input_tokens=9 WHERE id='a'"); err != nil {
				return err
			}
		}
		return nil
	}, func(page []LocalHermesSessionRow) error { sessions = append(sessions, page...); return nil })
	if err != nil || len(first) != 257 || first[0].Role != "user" || len(sessions) != 2 || sessions[0].InputTokens.Valid {
		t.Fatalf("pinned: rows=%+v sessions=%+v err=%v", first, sessions, err)
	}
	var again []LocalHermesRow
	err = StreamLocalHermesSnapshot(context.Background(), path, func(page []LocalHermesRow) error { again = append(again, page...); return nil }, func(page []LocalHermesSessionRow) error {
		if page[0].ID == "a" && page[0].InputTokens.Int64 != 9 {
			t.Errorf("stale session: %+v", page[0])
		}
		return nil
	})
	if err != nil || len(again) != 257 || again[0].Role != "tool" {
		t.Fatalf("resweep: %+v %v", again, err)
	}
}

func TestStreamLocalHermesSnapshotCallbackAndMalformedFailClosed(t *testing.T) {
	db, path := hermesPageTestDB(t, "CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)", "CREATE TABLE sessions (id TEXT PRIMARY KEY)", "INSERT INTO messages VALUES (1,'a','user',1795626000)", "INSERT INTO sessions VALUES ('a')")
	sentinel := errors.New("stop")
	count := 0
	err := StreamLocalHermesSnapshot(context.Background(), path, func([]LocalHermesRow) error { count++; return sentinel }, func([]LocalHermesSessionRow) error { t.Fatal("session callback after error"); return nil })
	if !errors.Is(err, sentinel) || count != 1 {
		t.Fatalf("callback: %v %d", err, count)
	}
	if _, err = db.Exec("UPDATE messages SET role=NULL"); err != nil {
		t.Fatal(err)
	}
	err = StreamLocalHermesSnapshot(context.Background(), path, func([]LocalHermesRow) error { t.Fatal("bad page emitted"); return nil }, func([]LocalHermesSessionRow) error { return nil })
	if err == nil {
		t.Fatal("invalid row accepted")
	}
}

func TestStreamLocalHermesSnapshotTypedMainFileChange(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)")
	for id := 1; id <= 257; id++ {
		if _, err := db.Exec("INSERT INTO messages VALUES (?,'a','user',1795626000)", id); err != nil {
			t.Fatal(err)
		}
	}
	seen := 0
	err := StreamLocalHermesSnapshot(context.Background(), path, func(rows []LocalHermesRow) error {
		seen += len(rows)
		if seen == 256 {
			changed := time.Now().Add(-time.Hour)
			return os.Chtimes(path, changed, changed)
		}
		return nil
	}, nil)
	if !errors.Is(err, ErrLocalHermesSnapshotChanged) || seen != 256 {
		t.Fatalf("changed main file must reject incomplete snapshot: pages=%d err=%v", seen, err)
	}
	seen = 0
	if err := StreamLocalHermesSnapshot(context.Background(), path, func(rows []LocalHermesRow) error {
		seen += len(rows)
		return nil
	}, nil); err != nil || seen != 257 {
		t.Fatalf("fresh stable sweep failed: pages=%d err=%v", seen, err)
	}
}

func TestStreamLocalHermesSnapshotPinnedWALCheckpoint(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY)")
	for id := 1; id <= 257; id++ {
		if _, err := db.Exec("INSERT INTO messages VALUES (?,'a','user',1795626000)", id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE messages SET role='assistant' WHERE id=257"); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	seen, checkpoints := 0, 0
	err = StreamLocalHermesSnapshot(context.Background(), path, func(page []LocalHermesRow) error {
		seen += len(page)
		if seen == 256 {
			// A SQLite checkpoint may update main-file metadata while the
			// read transaction still has a consistent pinned WAL snapshot.
			time.Sleep(10 * time.Millisecond)
			var busy, frames, copied int
			if err := db.QueryRow("PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &frames, &copied); err != nil {
				return err
			}
			if copied < 1 {
				return fmt.Errorf("checkpoint copied no frames")
			}
			checkpoints++
			current, err := os.Stat(path)
			if err != nil {
				return err
			}
			if !os.SameFile(before, current) || before.Size() != current.Size() || before.ModTime().Equal(current.ModTime()) {
				return fmt.Errorf("fixture did not change only main-file mtime")
			}
		}
		return nil
	}, nil)
	if !errors.Is(err, ErrLocalHermesSnapshotChanged) || seen != 256 || checkpoints != 1 {
		t.Fatalf("checkpoint must leave an explicitly incomplete sweep: rows=%d checkpoints=%d err=%v", seen, checkpoints, err)
	}
}
