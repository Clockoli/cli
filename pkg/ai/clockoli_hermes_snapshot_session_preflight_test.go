//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
)

func TestStreamLocalHermesSnapshotSessionsCheckIDsOnceAcrossManyPages(t *testing.T) {
	db, path := hermesPageTestDB(t,
		"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, input_tokens INTEGER)")
	const pages = 257
	const total = pages * localHermesMaxPageSize
	if _, err := db.Exec(fmt.Sprintf("WITH RECURSIVE ids(id) AS (SELECT 1 UNION ALL SELECT id+1 FROM ids WHERE id<%d) INSERT INTO sessions SELECT printf('s%%06d',id),id FROM ids", total)); err != nil {
		t.Fatal(err)
	}
	count := 0
	if err := StreamLocalHermesSnapshot(context.Background(), path, nil, func(rows []LocalHermesSessionRow) error {
		count += len(rows)
		return nil
	}); err != nil || count != total {
		t.Fatalf("snapshot sessions=%d err=%v", count, err)
	}
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	checks, pagesSeen := 0, 0
	err = localHermesSnapshotSessionPages(context.Background(), tx, func([]LocalHermesSessionRow) error {
		pagesSeen++
		return nil
	}, func(ctx context.Context, tx *sql.Tx) error {
		checks++
		return localHermesValidateSessionIDs(ctx, tx)
	}, nil)
	if err != nil || checks != 1 || pagesSeen != pages {
		t.Fatalf("pinned preflight: checks=%d pages=%d err=%v", checks, pagesSeen, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, rowID := range []int{1, total} {
		id := fmt.Sprintf("s%06d", rowID)
		if _, err := db.Exec("UPDATE sessions SET input_tokens=-1 WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
		count = 0
		err := StreamLocalHermesSnapshot(context.Background(), path, nil, func(rows []LocalHermesSessionRow) error {
			count += len(rows)
			return nil
		})
		want := 0
		if rowID != 1 {
			want = total - localHermesMaxPageSize
		}
		if !errors.Is(err, ErrLocalHermesInvalidMetadata) || count != want {
			t.Fatalf("malformed row %d: emitted=%d want=%d err=%v", rowID, count, want, err)
		}
		if _, err := db.Exec("UPDATE sessions SET input_tokens=? WHERE id=?", rowID, id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHermesSessionIDPreflightRejectsUnpagedMalformedIDs(t *testing.T) {
	for _, tc := range []struct {
		name, value string
	}{
		{"null", "NULL"},
		{"empty", "''"},
		{"nontext", "42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, path := hermesPageTestDB(t,
				"CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL)",
				"CREATE TABLE sessions (id PRIMARY KEY)",
				"INSERT INTO sessions VALUES ('a'),('b')")
			_, cursor, bound, done, err := ReadLocalHermesSessionPage(context.Background(), path, "", "", 1)
			if err != nil || done || cursor != "a" || bound != "b" {
				t.Fatalf("initial page: %q %q %t %v", cursor, bound, done, err)
			}
			if _, err := db.Exec("INSERT INTO sessions VALUES (" + tc.value + ")"); err != nil {
				t.Fatal(err)
			}
			called := false
			err = StreamLocalHermesSnapshot(context.Background(), path, nil, func([]LocalHermesSessionRow) error {
				called = true
				return nil
			})
			if !errors.Is(err, ErrLocalHermesInvalidMetadata) || called {
				t.Fatalf("snapshot accepted malformed %s: err=%v called=%t", tc.name, err, called)
			}
			rows, next, upper, complete, err := ReadLocalHermesSessionPage(context.Background(), path, cursor, bound, 1)
			if !errors.Is(err, ErrLocalHermesInvalidMetadata) || rows != nil || next != cursor || upper != bound || complete {
				t.Fatalf("continuation accepted malformed %s: %v %q %q %t %v", tc.name, rows, next, upper, complete, err)
			}
		})
	}
}
