//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
)

// ErrLocalHermesSnapshotChanged identifies a transient main-file change
// without exposing the private source path or an underlying SQLite error.
var ErrLocalHermesSnapshotChanged = errors.New("Hermes main file changed during snapshot")

// StreamLocalHermesSnapshot emits bounded candidate metadata pages from one
// pinned read transaction. Callers must only publish completeness after nil
// return: callbacks can have run before a later page, identity or commit error.
// Callback data must be copied if retained beyond the callback. No transcript
// content or tool arguments are projected.
func StreamLocalHermesSnapshot(ctx context.Context, path string, messages func([]LocalHermesRow) error, sessions func([]LocalHermesSessionRow) error) error {
	return StreamLocalHermesSnapshotWithInfo(ctx, path, nil, messages, sessions)
}

// LocalHermesSnapshotInfo describes the verified physical main file. Identity
// is a file identity, not a content digest; WAL changes may leave it unchanged.
type LocalHermesSnapshotInfo struct {
	SourceSize     int64
	SourceIdentity string
	// PhysicalStamp is provisional; only a second pinned probe after EOF can
	// establish that the main file and WAL remained physically unchanged.
	PhysicalStamp string
}

// StreamLocalHermesSnapshotWithInfo reports the held, opened-file-verified
// identity before any pages. It is provisional until the stream returns nil.
func StreamLocalHermesSnapshotWithInfo(ctx context.Context, path string, info func(LocalHermesSnapshotInfo) error, messages func([]LocalHermesRow) error, sessions func([]LocalHermesSessionRow) error) error {
	return streamLocalHermesSnapshotWithInfo(ctx, path, info, messages, sessions, nil, nil)
}

// Opening hooks are test-only, to exercise replacement of the pathname.
func streamLocalHermesSnapshot(ctx context.Context, path string, messages func([]LocalHermesRow) error, sessions func([]LocalHermesSessionRow) error, beforeOpen, afterOpen func()) error {
	return streamLocalHermesSnapshotWithInfo(ctx, path, nil, messages, sessions, beforeOpen, afterOpen)
}

func streamLocalHermesSnapshotWithInfo(ctx context.Context, path string, info func(LocalHermesSnapshotInfo) error, messages func([]LocalHermesRow) error, sessions func([]LocalHermesSessionRow) error, beforeOpen, afterOpen func()) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fh, err := openClockoliSource(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	initial, err := fh.Stat()
	if err != nil {
		return err
	}
	if !initial.Mode().IsRegular() {
		return fmt.Errorf("Hermes main file is not regular")
	}
	identity, err := clockoliJSONLFileID(fh, initial)
	if err != nil {
		return err
	}
	if identity == "" {
		return fmt.Errorf("Hermes main file identity unavailable")
	}
	stable := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		held, err := fh.Stat()
		if err != nil {
			return err
		}
		current, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !os.SameFile(initial, held) || !os.SameFile(initial, current) || initial.Size() != held.Size() || initial.Size() != current.Size() || !initial.ModTime().Equal(held.ModTime()) || !initial.ModTime().Equal(current.ModTime()) {
			return ErrLocalHermesSnapshotChanged
		}
		return nil
	}
	if err := stable(); err != nil {
		return err
	}
	if beforeOpen != nil {
		beforeOpen()
	}
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if afterOpen != nil {
		afterOpen()
	}
	// The driver file control observes the physical main file opened by this conn.
	checkOpened := func() error {
		return conn.Raw(func(driverConn any) error { return openCodeSQLiteOpenedMainFileMatches(driverConn, identity) })
	}
	if err := checkOpened(); err != nil {
		return err
	}
	if err := stable(); err != nil {
		return err
	}
	if info != nil {
		stamp, err := localHermesPhysicalStamp(path)
		if err != nil {
			return err
		}
		if err := info(LocalHermesSnapshotInfo{SourceSize: initial.Size(), SourceIdentity: identity, PhysicalStamp: stamp}); err != nil {
			return err
		}
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := localHermesSnapshotMessagePages(ctx, tx, messages, localHermesValidateMessageIDs, stable); err != nil {
		return err
	}
	if err := localHermesSnapshotSessionPages(ctx, tx, sessions, localHermesValidateSessionIDs, stable); err != nil {
		return err
	}
	if err := stable(); err != nil {
		return err
	}
	if err := checkOpened(); err != nil {
		return err
	}
	return tx.Commit()
}

// localHermesPhysicalStamp includes main and WAL file identity, size, mtime
// and platform stat metadata (notably ctime on Unix). Only its keyed digest
// may be persisted. It is an invalidation hint, never an incremental cursor.
func localHermesPhysicalStamp(path string) (string, error) {
	h := sha256.New()
	for _, name := range []string{path, path + "-wal"} {
		f, err := openClockoliSource(name)
		if os.IsNotExist(err) && name != path {
			fmt.Fprint(h, "absent;")
			continue
		}
		if err != nil {
			return "", err
		}
		st, err := f.Stat()
		if err == nil && !st.Mode().IsRegular() {
			err = ErrLocalHermesSnapshotChanged
		}
		if err == nil {
			current, e := os.Stat(name)
			if e != nil || !os.SameFile(st, current) {
				err = ErrLocalHermesSnapshotChanged
			}
		}
		if err == nil {
			fmt.Fprintf(h, "%d:%d;", st.Size(), st.ModTime().UnixNano())
			v := reflect.ValueOf(st.Sys())
			if v.Kind() == reflect.Pointer && !v.IsNil() {
				v = v.Elem()
			}
			changeClock := false
			if v.Kind() == reflect.Struct {
				for _, field := range []string{"Dev", "Ino", "Ctimespec", "Ctim", "Ctime", "FileIndexHigh", "FileIndexLow", "VolumeSerialNumber", "CreationTime"} {
					f := v.FieldByName(field)
					if f.IsValid() && f.CanInterface() {
						if field == "Ctimespec" || field == "Ctim" || field == "Ctime" {
							changeClock = true
						}
						fmt.Fprintf(h, "%s=%v;", field, f.Interface())
					}
				}
			}
			if !changeClock {
				if change, ok := clockoliChangeClock(f, st); ok {
					id, e := clockoliJSONLFileID(f, st)
					if e != nil || id == "" {
						f.Close()
						return "", ErrLocalHermesSnapshotChanged
					}
					fmt.Fprintf(h, "id=%s;change=%s;", id, change)
					changeClock = true
				}
			}
			if !changeClock {
				// An mtime-restored in-place WAL edit is invisible to size and
				// creation time. Keep collection available but disable the cache.
				_ = f.Close()
				return "", nil
			}
		}
		_ = f.Close()
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ProbeLocalHermesPhysicalSnapshot avoids projecting rows only when the main
// and WAL match a prior EOF sweep. Verify SQLite's opened main file under a
// pinned read transaction, checking the physical state again before commit.
func ProbeLocalHermesPhysicalSnapshot(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	before, err := localHermesPhysicalStamp(path)
	if err != nil {
		return "", err
	}
	f, err := openClockoliSource(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	identity, err := clockoliJSONLFileID(f, st)
	if err != nil {
		return "", err
	}
	db, err := openAISQLiteDB(ctx, path)
	if err != nil {
		return "", err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	check := func() error {
		return conn.Raw(func(driverConn any) error { return openCodeSQLiteOpenedMainFileMatches(driverConn, identity) })
	}
	if err = check(); err != nil {
		return "", err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var n int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('messages','sessions')`).Scan(&n); err != nil {
		return "", err
	}
	if n != 2 {
		return "", nil
	}
	if err = check(); err != nil {
		return "", err
	}
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(st, current) {
		return "", ErrLocalHermesSnapshotChanged
	}
	after, err := localHermesPhysicalStamp(path)
	if err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	if before != after {
		return "", nil
	}
	return before, nil
}

// The one full-table ID check is pinned with all message pages. The optional
// per-page check is reserved for independent page transactions.
func localHermesSnapshotMessagePages(ctx context.Context, tx *sql.Tx, messages func([]LocalHermesRow) error, validateIDs func(context.Context, *sql.Tx) error, stable func() error) error {
	if _, err := localHermesColumns(ctx, tx, "messages"); err != nil {
		return localHermesPageError(ctx, err)
	}
	if err := validateIDs(ctx, tx); err != nil {
		return localHermesPageError(ctx, err)
	}
	var messageAfter, messageBound int64
	for {
		page, next, bound, done, err := localHermesMessagePageTxChecked(ctx, tx, messageAfter, messageBound, localHermesMaxPageSize, true)
		if err != nil {
			return err
		}
		if stable != nil {
			if err := stable(); err != nil {
				return err
			}
		}
		if len(page) > 0 && messages != nil {
			if err := messages(page); err != nil {
				return err
			}
		}
		if done {
			break
		}
		if next <= messageAfter {
			return fmt.Errorf("Hermes message cursor did not advance")
		}
		messageAfter, messageBound = next, bound
	}
	return nil
}

// Validate all session IDs once in the pinned transaction; independent pages
// validate each time because their read transactions can observe new writers.
func localHermesSnapshotSessionPages(ctx context.Context, tx *sql.Tx, sessions func([]LocalHermesSessionRow) error, validateIDs func(context.Context, *sql.Tx) error, stable func() error) error {
	if _, err := localHermesColumns(ctx, tx, "sessions"); err != nil {
		return localHermesPageError(ctx, err)
	}
	if err := validateIDs(ctx, tx); err != nil {
		return localHermesPageError(ctx, err)
	}
	var sessionAfter, sessionBound string
	for {
		page, next, bound, done, err := localHermesSessionPageTxChecked(ctx, tx, sessionAfter, sessionBound, localHermesMaxPageSize, true)
		if err != nil {
			return err
		}
		if stable != nil {
			if err := stable(); err != nil {
				return err
			}
		}
		if len(page) > 0 && sessions != nil {
			if err := sessions(page); err != nil {
				return err
			}
		}
		if done {
			break
		}
		if strings.Compare(next, sessionAfter) <= 0 {
			return fmt.Errorf("Hermes session cursor did not advance")
		}
		sessionAfter, sessionBound = next, bound
	}
	return nil
}
