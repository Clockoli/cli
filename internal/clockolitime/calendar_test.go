package clockolitime

import (
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalCalendarOnlyWritesOnePrivateResult(t *testing.T) {
	fixture, _ := transportFixture(t)
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(root, 0700); e != nil {
		t.Fatal(e)
	}
	dir := filepath.Join(root, "bridge")
	if e = os.Rename(fixture, dir); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	snap, e := LatestLocalTransport(dir)
	if e != nil {
		t.Fatal(e)
	}
	for _, value := range []string{"first", "second"} {
		if e = WriteCalendar(snap, []byte(value)); e != nil {
			t.Fatal(e)
		}
		info, e := os.Stat(filepath.Join(dir, CalendarFile))
		if e != nil || privatefs.Perm(filepath.Join(dir, CalendarFile), info) != 0600 {
			t.Fatal("unsafe result")
		}
		if _, e = LoadTransport(dir, transportNonce); e != nil {
			t.Fatal("changed bridge")
		}
	}
	if e = os.Remove(filepath.Join(dir, CalendarFile)); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(transportNonce+".complete.json", filepath.Join(dir, CalendarFile)); e != nil {
		t.Fatal(e)
	}
	if WriteCalendar(snap, []byte("error")) == nil {
		t.Fatal("symlink accepted")
	}
	if _, e = LoadTransport(dir, transportNonce); e != nil {
		t.Fatal("damaged marker")
	}
}
