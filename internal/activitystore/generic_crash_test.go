//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"database/sql/driver"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
)

// Exit while replacing the source, after mutating its rows and before
// committing. The trigger is temporary and only installed in a child test.
func TestGenericInterruptedTransaction(t *testing.T) {
	ctx := t.Context()
	dir := os.Getenv("CLOCKOLI_TEST_NEW_DIR")
	child := dir != ""
	if child {
		if os.Mkdir(dir, 0700) != nil {
			t.Fatal("fresh test directory required")
		}
		sqlite.MustRegisterScalarFunction("stop_test_process", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
			os.Exit(74)
			return nil, nil
		})
	} else {
		dir = filepath.Join(t.TempDir(), "new")
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGenericInterruptedTransaction$")
		cmd.Env = append(os.Environ(), "CLOCKOLI_TEST_NEW_DIR="+dir)
		raw, e := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(e, &exit) || exit.ExitCode() != 74 {
			t.Fatalf("expected interrupted writer: %v %s", e, raw)
		}
	}
	s, e := Open(ctx, Options{ConfigDir: dir})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	id, e := s.SourceID("kilocode", "json", filepath.Join(dir, "ui_messages.json"))
	if e != nil {
		t.Fatal(e)
	}
	b := batch(id)
	b.Source.Harness, b.Source.Type = "kilocode", "json"
	if child {
		if e = s.Apply(ctx, b); e != nil {
			t.Fatal(e)
		}
		if _, e = s.db.Exec(`CREATE TEMP TRIGGER stop_before_commit AFTER INSERT ON usage_events BEGIN SELECT stop_test_process(); END`); e != nil {
			t.Fatal(e)
		}
	}
	old, ok, e := s.Cursor(ctx, id)
	if e != nil || !ok || old.Generation != 1 || old.Fingerprint != b.Source.Fingerprint {
		t.Fatal("cursor drift")
	}
	if got := counts(t, s); got[0] != 1 || got[4] != 1 {
		t.Fatal("rows drifted")
	}
	b.Replace = true
	b.Expected = &old
	b.Source.Generation++
	b.Source.Fingerprint = strings.Repeat("f", 64)
	b.Usage[0].OutputTokens = ptr(8)
	if e = s.Apply(ctx, b); e != nil {
		t.Fatal(e)
	}
	if child {
		t.Fatal("crash trigger missed")
	}
	if got := counts(t, s); got[0] != 1 || got[4] != 1 {
		t.Fatal("duplicated after recovery")
	}
	if v, ok, e := s.Cursor(ctx, id); !ok || e != nil || v.Generation != 2 {
		t.Fatal("recovery failed")
	}
}
