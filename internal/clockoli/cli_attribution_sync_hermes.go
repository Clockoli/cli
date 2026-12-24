package clockoli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	"github.com/Clockoli/cli/pkg/ai"
	"modernc.org/sqlite"
)

const automaticHermesMaxBytes int64 = 256 << 20

var errAutomaticHermesSeal = errors.New("Hermes snapshot unavailable")

type hermesInputFile struct {
	info   os.FileInfo
	exists bool
}

func hermesInputState(path string) ([3]hermesInputFile, error) {
	var state [3]hermesInputFile
	for i, suffix := range []string{"", "-wal", "-journal"} {
		info, err := os.Lstat(path + suffix)
		if errors.Is(err, os.ErrNotExist) && i != 0 {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() < 0 {
			return state, errAutomaticHermesSeal
		}
		state[i] = hermesInputFile{info, true}
	}
	// SQLite may update shared-memory coordination when a read-only reader opens;
	// its bytes are not committed history, but it must never be a symlink.
	if info, err := os.Lstat(path + "-shm"); err == nil {
		if !info.Mode().IsRegular() {
			return state, errAutomaticHermesSeal
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return state, errAutomaticHermesSeal
	}
	return state, nil
}
func (f hermesInputFile) size() int64 {
	if !f.exists {
		return 0
	}
	return f.info.Size()
}
func sameHermesInput(a, b [3]hermesInputFile) bool {
	for i := range a {
		if a[i].exists != b[i].exists {
			return false
		}
		if a[i].exists && (!os.SameFile(a[i].info, b[i].info) || a[i].info.Size() != b[i].info.Size() || !a[i].info.ModTime().Equal(b[i].info.ModTime())) {
			return false
		}
	}
	return true
}

// An ephemeral change hint, not a persisted proof of SQLite contents. In
// particular, ctime catches in-place edits whose size and mtime were restored.
func hermesInputPhysicalStamp(path string) (string, error) {
	state, err := hermesInputState(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for i, file := range state {
		if !file.exists {
			fmt.Fprint(h, "absent;")
			continue
		}
		fmt.Fprintf(h, "%d:%d;", file.info.Size(), file.info.ModTime().UnixNano())
		if runtime.GOOS == "windows" {
			v, ok := activitycollect.PhysicalFileVersion(path + [...]string{"", "-wal", "-journal"}[i])
			if !ok {
				return "", errAutomaticHermesSeal
			}
			fmt.Fprint(h, v)
			continue
		}
		v := reflect.ValueOf(file.info.Sys())
		if v.Kind() == reflect.Pointer && !v.IsNil() {
			v = v.Elem()
		}
		if v.Kind() == reflect.Struct {
			for _, field := range []string{"Dev", "Ino", "Ctimespec", "Ctim", "Ctime", "FileIndexHigh", "FileIndexLow", "VolumeSerialNumber"} {
				f := v.FieldByName(field)
				if f.IsValid() && f.CanInterface() {
					fmt.Fprintf(h, "%s=%v;", field, f.Interface())
				}
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// automaticSealedHermesState reads exactly one discovered state via SQLite's
// WAL-aware read snapshot. VACUUM INTO does not checkpoint or write to the live
// main database; its output is a standalone rollback-journal database.
func automaticSealedHermesState(parent context.Context, root string, sources []ai.LocalActivitySource) (string, error) {
	if len(sources) != 1 || sources[0].Harness != "hermes" || sources[0].Type != "sqlite" || !filepath.IsAbs(sources[0].Path) || sources[0].FileIdentity == "" {
		return "", errAutomaticHermesSeal
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	path := sources[0].Path
	before, err := hermesInputState(path)
	if err != nil {
		return "", errAutomaticHermesSeal
	}
	physicalBefore, err := hermesInputPhysicalStamp(path)
	if err != nil {
		return "", errAutomaticHermesSeal
	}
	held, err := os.Open(path)
	if err != nil {
		return "", errAutomaticHermesSeal
	}
	defer held.Close()
	heldInfo, err := held.Stat()
	if err != nil || !os.SameFile(heldInfo, before[0].info) {
		return "", errAutomaticHermesSeal
	}
	heldIdentity, err := ai.HermesMainFileIdentity(held, heldInfo)
	if err != nil || heldIdentity == "" || heldIdentity != sources[0].FileIdentity {
		return "", errAutomaticHermesSeal
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return "", errAutomaticHermesSeal
	}
	dir, err := os.Lstat(root)
	if err != nil || !dir.IsDir() || privatefs.Perm(root, dir) != 0700 {
		return "", errAutomaticHermesSeal
	}
	temp, err := os.CreateTemp(root, ".hermes-snapshot-*")
	if err != nil {
		return "", errAutomaticHermesSeal
	}
	tempPath := temp.Name()
	_ = temp.Close()
	defer func() {
		_ = os.Remove(tempPath)
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			_ = os.Remove(tempPath + suffix)
		}
	}()
	if err = os.Remove(tempPath); err != nil {
		return "", errAutomaticHermesSeal
	}
	u := url.URL{Scheme: "file", Path: sqliteURIPath(path), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return "", errAutomaticHermesSeal
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return "", errAutomaticHermesSeal
	}
	defer conn.Close()
	checkOpened := func() error {
		return conn.Raw(func(driverConn any) error {
			control, ok := driverConn.(sqlite.OpenedMainFileIdentity)
			if !ok {
				return errAutomaticHermesSeal
			}
			identity, e := control.FileControlMainFileIdentity()
			if e != nil || fmt.Sprintf("%d:%d", identity.Device, identity.File) != heldIdentity {
				return errAutomaticHermesSeal
			}
			return nil
		})
	}
	if checkOpened() != nil {
		return "", errAutomaticHermesSeal
	}
	// Validate schema and basic corruption before publishing. The SQL reads and
	// VACUUM each see committed WAL rows; changed source metadata fails closed.
	for _, query := range []string{
		`select id,started_at,ended_at,title,cwd,git_repo_root,git_branch,parent_session_id from sessions limit 0`,
		`select id,session_id,timestamp,content,message_uid,role,display_kind,_compressed_summary from messages limit 0`,
	} {
		rows, e := conn.QueryContext(ctx, query)
		if e != nil {
			return "", errAutomaticHermesSeal
		}
		e = rows.Close()
		if e != nil {
			return "", errAutomaticHermesSeal
		}
	}
	// The main file may be mostly free pages. Bound the estimated compacted
	// output before VACUUM; never allocate an unbounded second database.
	var pages, freePages, pageSize int64
	if conn.QueryRowContext(ctx, "pragma page_count").Scan(&pages) != nil ||
		conn.QueryRowContext(ctx, "pragma freelist_count").Scan(&freePages) != nil ||
		conn.QueryRowContext(ctx, "pragma page_size").Scan(&pageSize) != nil ||
		pages < 0 || freePages < 0 || freePages > pages || pageSize <= 0 ||
		pages-freePages > automaticHermesMaxBytes/pageSize {
		return "", errAutomaticHermesSeal
	}
	var integrity string
	if conn.QueryRowContext(ctx, "pragma quick_check(1)").Scan(&integrity) != nil || integrity != "ok" {
		return "", errAutomaticHermesSeal
	}
	// SQLite VACUUM INTO requires the target not to exist. The parent is private;
	// quote the generated filename as an SQL string, never a source-controlled path.
	quoted := strings.ReplaceAll(tempPath, "'", "''")
	if _, err = conn.ExecContext(ctx, "VACUUM INTO '"+quoted+"'"); err != nil {
		return "", errAutomaticHermesSeal
	}
	after, err := hermesInputState(path)
	physicalAfter, physicalErr := hermesInputPhysicalStamp(path)
	if err != nil || physicalErr != nil || physicalBefore != physicalAfter || !sameHermesInput(before, after) || checkOpened() != nil || ctx.Err() != nil {
		return "", errAutomaticHermesSeal
	}
	heldAfter, err := held.Stat()
	if err != nil {
		return "", errAutomaticHermesSeal
	}
	resolved, resolvedErr := filepath.EvalSymlinks(path)
	if !os.SameFile(heldInfo, heldAfter) || !os.SameFile(heldAfter, after[0].info) ||
		heldInfo.Size() != heldAfter.Size() || !heldInfo.ModTime().Equal(heldAfter.ModTime()) || resolvedErr != nil || resolved != path {
		return "", errAutomaticHermesSeal
	}
	info, err := os.Lstat(tempPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > automaticHermesMaxBytes || ai.CheckHermesSourceSealed(tempPath) != nil {
		return "", errAutomaticHermesSeal
	}
	if err = os.Chmod(tempPath, 0600); err != nil {
		return "", errAutomaticHermesSeal
	}
	f, err := os.OpenFile(tempPath, os.O_RDWR, 0)
	if err != nil {
		return "", errAutomaticHermesSeal
	}
	hash := sha256.New()
	n, e := io.Copy(hash, io.LimitReader(f, automaticHermesMaxBytes+1))
	if e == nil {
		e = f.Sync()
	}
	_ = f.Close()
	if e != nil || n != info.Size() || n > automaticHermesMaxBytes {
		return "", errAutomaticHermesSeal
	}
	destination := filepath.Join(root, "hermes-"+hex.EncodeToString(hash.Sum(nil))+".sqlite")
	// A create-once hard link publishes fully synced bytes without replacing a
	// previous digest; reject a poisoned pre-existing name instead of overwriting.
	if err = os.Link(tempPath, destination); err != nil && !errors.Is(err, os.ErrExist) {
		return "", errAutomaticHermesSeal
	}
	if err != nil { // Existing digest: revalidate content, ownership and sidecars.
		existing, e := os.Lstat(destination)
		if e != nil || !existing.Mode().IsRegular() || privatefs.Perm(destination, existing) != 0600 || existing.Size() != n || ai.CheckHermesSourceSealed(destination) != nil {
			return "", errAutomaticHermesSeal
		}
		r, e := os.Open(destination)
		if e != nil {
			return "", errAutomaticHermesSeal
		}
		check := sha256.New()
		count, e := io.Copy(check, io.LimitReader(r, automaticHermesMaxBytes+1))
		_ = r.Close()
		if e != nil || count != n || !strings.EqualFold(hex.EncodeToString(check.Sum(nil)), hex.EncodeToString(hash.Sum(nil))) {
			return "", errAutomaticHermesSeal
		}
	} else {
		d, e := os.Open(root)
		if e != nil {
			return "", errAutomaticHermesSeal
		}
		e = privatefs.SyncDirectory(d)
		_ = d.Close()
		if e != nil {
			_ = os.Remove(destination)
			return "", errAutomaticHermesSeal
		}
	}
	return destination, nil
}
