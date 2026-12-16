package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestPreparationLargeSelectedSourceUsesBoundedPhysicalIdentity(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin physical change counter")
	}
	if testing.Short() {
		t.Skip("sparse large-file fixture")
	}
	root := t.TempDir()
	put := func(name string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	journal := put("selected.jsonl")
	f, err := os.OpenFile(journal, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(8 << 30); err != nil {
		f.Close()
		t.Skipf("sparse fixture unsupported: %v", err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	c := AttributionRunPreparation{SourceMap: put("map"), IdentityKey: put("identity"), AliasKey: put("alias"), Graph: put("graph")}
	inventory := map[string]attributionsource.Entry{"one": {Agent: "claude", SourcePath: journal, NativeSessionID: "native"}}
	begin := time.Now()
	before, err := runPreparationInputs(clockolitime.AttributionSnapshot{}, c, inventory)
	if err != nil || before == "" {
		t.Fatalf("large selected source: %v", err)
	}
	if elapsed := time.Since(begin); elapsed > 4*time.Second {
		t.Fatalf("read entire sparse source (%s)", elapsed)
	}
	info, err := os.Stat(journal)
	if err != nil {
		t.Fatal(err)
	}
	f, err = os.OpenFile(journal, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte("changed!!"), 0); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(journal, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := runPreparationInputs(clockolitime.AttributionSnapshot{}, c, inventory)
	if err != nil || after == before {
		t.Fatalf("same-size restored-mtime edit accepted: %v", err)
	}
}

func TestAutomaticProgressRejectsUnverifiedSelectedJSONL(t *testing.T) {
	ctx := context.Background()
	root := automaticProgressRoot(t)
	s, err := activitystore.Open(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "selected.jsonl")
	body := []byte(`{"type":"user","timestamp":"2026-12-10T10:00:00Z","sessionId":"native","message":{"role":"user","content":"synthetic"}}` + "\n")
	if err = os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	src := ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}
	if out, e := activitycollect.Collect(ctx, s, src); e != nil || out.Status != "complete" {
		t.Fatalf("collect: %+v %v", out, e)
	}
	id, err := s.SourceID("claude", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	cursor, ok, err := s.Cursor(ctx, id)
	if err != nil || !ok {
		t.Fatal(err)
	}
	verified, err := activitycollect.VerifiedJSONLSource(ctx, s, src, cursor)
	if err != nil || !verified {
		s.Close()
		if runtime.GOOS == "windows" || runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
			t.Fatalf("missing native physical version: %v", err)
		}
		t.Skip("platform lacks verified physical change counter")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"claude\x00" + path: true}
	p, err := newAutomaticProgress(ctx, root, "scope", allowed, "")
	if err != nil {
		t.Fatal(err)
	}
	before := p.sourceInputs["claude\x00"+path]
	entry := attributionsource.Entry{Agent: "claude", SourcePath: path, NativeSessionID: "native"}
	if err := p.commit(map[string]attributionsource.Entry{"one": entry}); err != nil {
		t.Fatal(err)
	}
	p.close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte("X"), 18); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	p, err = newAutomaticProgress(ctx, root, "scope", allowed, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if p.sourceInputs["claude\x00"+path] == before {
		t.Fatal("restored-mtime rewrite replayed completion")
	}
	if done, err := p.done(entry); err != nil || done {
		t.Fatalf("old completion reused after physical rewrite: done=%t err=%v", done, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "activity.sqlite"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := newAutomaticProgress(ctx, root, "scope", allowed, ""); err == nil {
		t.Fatal("unavailable JSONL physical proof accepted")
	}
}

func TestSQLiteInputVersionBindsWALRewriteAndAbsence(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin physical change counter")
	}
	root := t.TempDir()
	path := filepath.Join(root, "synthetic.sqlite")
	if err := os.WriteFile(path, []byte("main-data"), 0600); err != nil {
		t.Fatal(err)
	}
	without, err := runSQLiteInputVersion(path)
	if err != nil {
		t.Fatal(err)
	}
	wal := path + "-wal"
	if err := os.WriteFile(wal, []byte("first WAL record"), 0600); err != nil {
		t.Fatal(err)
	}
	with, err := runSQLiteInputVersion(path)
	if err != nil || with == without {
		t.Fatalf("WAL appearance did not change input: %v", err)
	}
	info, err := os.Stat(wal)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wal, []byte("other WAL record"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(wal, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	changed, err := runSQLiteInputVersion(path)
	if err != nil || changed == with {
		t.Fatalf("same-size restored-mtime WAL rewrite accepted: %v", err)
	}
	if err := os.Remove(wal); err != nil {
		t.Fatal(err)
	}
	back, err := runSQLiteInputVersion(path)
	if err != nil || back != without {
		t.Fatalf("WAL absence not reproducible: %v", err)
	}
	if err := os.Symlink(path, wal); err != nil {
		t.Fatal(err)
	}
	if _, err := runSQLiteInputVersion(path); err == nil {
		t.Fatal("symlink WAL accepted")
	}
}
