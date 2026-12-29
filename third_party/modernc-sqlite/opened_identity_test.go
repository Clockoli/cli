//go:build (darwin || linux || windows) && (amd64 || arm64)

package sqlite_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	sqlite "modernc.org/sqlite"
)

func db(t *testing.T, path string) *sql.DB {
	t.Helper()
	d, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { d.Close() })
	return d
}
func seed(t *testing.T, path string) {
	t.Helper()
	d := db(t, path)
	if _, e := d.Exec("CREATE TABLE x (n INTEGER); INSERT INTO x VALUES(1)"); e != nil {
		t.Fatal(e)
	}
	if e := d.Close(); e != nil {
		t.Fatal(e)
	}
}
func opened(t *testing.T, d *sql.DB) (*sql.Conn, sqlite.FileIdentity) {
	t.Helper()
	c, e := d.Conn(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	var got sqlite.FileIdentity
	e = c.Raw(func(v any) error {
		var ok bool
		impl, ok := v.(sqlite.OpenedMainFileIdentity)
		if !ok {
			return fmt.Errorf("driver connection does not support identity: %T", v)
		}
		got, e = impl.FileControlMainFileIdentity()
		return e
	})
	if e != nil {
		c.Close()
		t.Fatal(e)
	}
	return c, got
}
func same(t *testing.T, path string, id sqlite.FileIdentity) {
	t.Helper()
	stat, e := pathIdentity(path)
	if e != nil {
		t.Fatal(e)
	}
	if id != stat {
		t.Fatalf("identity mismatch opened=%+v path=%+v", id, stat)
	}
}

func TestOpeningWindowABA(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.db")
	a := filepath.Join(dir, "a.db")
	b := filepath.Join(dir, "b.db")
	seed(t, path)
	seed(t, b)
	if e := os.Rename(path, a); e != nil {
		t.Fatal(e)
	}
	d := db(t, path) // sql.Open does not open the physical file yet.
	if e := os.Rename(b, path); e != nil {
		t.Fatal(e)
	}
	c, id := opened(t, d)
	defer c.Close()
	same(t, path, id)
	ai, e := pathIdentity(a)
	if e != nil {
		t.Fatal(e)
	}
	if id == ai {
		t.Fatal("observed original A instead of B")
	}
	if runtime.GOOS == "windows" {
		// The default Windows VFS may prevent renaming an opened database.
		// Opening-window attribution above remains checked on that target.
		return
	}
	// Path may revert to A; the pinned connection must still report B.
	if e := os.Rename(path, b); e != nil {
		t.Fatal(e)
	}
	if e := os.Rename(a, path); e != nil {
		t.Fatal(e)
	}
	var after sqlite.FileIdentity
	if e := c.Raw(func(v any) error {
		after, _ = v.(sqlite.OpenedMainFileIdentity).FileControlMainFileIdentity()
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if id != after {
		t.Fatalf("opened file changed: %v -> %v", id, after)
	}
}
func TestSameBytesDifferentInode(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "main.db")
	old := filepath.Join(dir, "old.db")
	seed(t, p)
	d := db(t, p)
	c, id := opened(t, d)
	defer c.Close()
	bytes, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	if runtime.GOOS == "windows" {
		if e := c.Close(); e != nil {
			t.Fatal(e)
		}
		if e := d.Close(); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.Rename(p, old); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, bytes, 0600); e != nil {
		t.Fatal(e)
	}
	now, e := pathIdentity(p)
	if e != nil {
		t.Fatal(e)
	}
	if id == now {
		t.Fatal("different inode undetected")
	}
	oldid, e := pathIdentity(old)
	if e != nil {
		t.Fatal(e)
	}
	if oldid != id {
		t.Fatalf("opened identity drift: %v != %v", oldid, id)
	}
}
func TestOSIdentityEquivalence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "main.db")
	seed(t, p)
	d := db(t, p)
	c, id := opened(t, d)
	defer c.Close()
	same(t, p, id)
}
func TestRejectMemoryDatabase(t *testing.T) {
	d := db(t, ":memory:")
	c, e := d.Conn(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	e = c.Raw(func(v any) error {
		_, err := v.(sqlite.OpenedMainFileIdentity).FileControlMainFileIdentity()
		return err
	})
	if e == nil {
		t.Fatal("accepted memory database as a physical file")
	}
}
func TestWriterHelper(t *testing.T) {
	if os.Getenv("IDENTITY_WRITER") != "1" {
		return
	}
	d, e := sql.Open("sqlite", os.Getenv("IDENTITY_PATH"))
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	for i := 0; i < 30; i++ {
		if _, e := d.Exec("INSERT INTO x VALUES(?)", i); e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			if e := os.WriteFile(os.Getenv("IDENTITY_READY"), []byte("ready"), 0600); e != nil {
				t.Fatal(e)
			}
		}
		if _, e := d.Exec("PRAGMA wal_checkpoint(PASSIVE)"); e != nil {
			t.Fatal(e)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
func TestCrossProcessWAL(t *testing.T) {
	p := filepath.Join(t.TempDir(), "main.db")
	d := db(t, p)
	if _, e := d.Exec("PRAGMA journal_mode=WAL; CREATE TABLE x(n INTEGER)"); e != nil {
		t.Fatal(e)
	}
	c, id := opened(t, d)
	defer c.Close()
	same(t, p, id)
	ready := filepath.Join(filepath.Dir(p), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestWriterHelper$")
	cmd.Env = append(os.Environ(), "IDENTITY_WRITER=1", "IDENTITY_PATH="+p, "IDENTITY_READY="+ready)
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, e := os.Stat(ready); e == nil {
			break
		}
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			t.Fatal("writer never became ready")
		}
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		if _, e := c.ExecContext(context.Background(), "PRAGMA wal_checkpoint(PASSIVE)"); e != nil {
			cmd.Process.Kill()
			t.Fatal(e)
		}
		time.Sleep(time.Millisecond)
	}
	if e := cmd.Wait(); e != nil {
		t.Fatalf("writer: %v", e)
	}
	var count int
	if e := c.QueryRowContext(context.Background(), "SELECT count(*) FROM x").Scan(&count); e != nil {
		t.Fatal(e)
	}
	if count != 30 {
		t.Fatalf("count=%d", count)
	}
	if _, e := c.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)"); e != nil {
		t.Fatal(e)
	}
	same(t, p, id)
}
