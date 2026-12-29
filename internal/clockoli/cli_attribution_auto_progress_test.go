package clockoli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestAutomaticProgressNewlyEligibleFutureEvidenceOnlyReopensItsSource(t *testing.T) {
	ctx := context.Background()
	root := automaticProgressRoot(t)
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	allowed := map[string]bool{}
	entries := map[string]attributionsource.Entry{}
	for _, name := range []string{"future", "unchanged"} {
		path := filepath.Join(root, name+".jsonl")
		stamp := "2026-12-10T10:00:00Z"
		if name == "future" {
			stamp = "2026-12-11T10:00:00Z"
		}
		body := fmt.Sprintf("{\"type\":\"user\",\"timestamp\":%q,\"sessionId\":%q,\"message\":{\"role\":\"user\",\"content\":\"synthetic task\"}}\n", stamp, name)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if result, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}); err != nil || result.Status != "complete" || result.Observations == 0 {
			t.Fatalf("collect %s: %+v %v", name, result, err)
		}
		allowed["claude\x00"+path] = true
		entries[name] = attributionsource.Entry{Agent: "claude", SourcePath: path, NativeSessionID: name}
	}
	makeProgress := func(cutoff string) *automaticProgress {
		t.Helper()
		p, err := newAutomaticProgress(ctx, root, "fixed scope", allowed, "", cutoff)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.close)
		return p
	}
	first := makeProgress("2026-12-11T00:00:00Z")
	if err := first.commit(entries); err != nil {
		t.Fatal(err)
	}
	for _, cutoff := range []string{"2026-12-11T00:00:00Z", "2026-12-12T00:00:00Z"} {
		p := makeProgress(cutoff)
		for name, entry := range entries {
			done, err := p.done(entry)
			want := name == "unchanged" || cutoff == "2026-12-11T00:00:00Z"
			if err != nil || done != want {
				t.Fatalf("%s at %s: done=%t want=%t err=%v", name, cutoff, done, want, err)
			}
		}
		if cutoff == "2026-12-12T00:00:00Z" {
			if err := p.commit(map[string]attributionsource.Entry{"future": entries["future"]}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if done, err := makeProgress("2026-12-13T00:00:00Z").done(entries["future"]); err != nil || !done {
		t.Fatalf("later boundary without new evidence churned completion: %t %v", done, err)
	}
}

func TestAutomaticProgressHeadOnlyReplayKeepsDBBackedCompletion(t *testing.T) {
	root := automaticProgressRoot(t)
	automaticProgressFixture(t, root)
	snapshot := clockolitime.TransportSnapshot{Repository: clockolitime.RepositoryScope{ID: 42, Branch: "clockoli/users/7", StorageLogin: "tester", HeadSHA: strings.Repeat("a", 40)}}
	entry := attributionsource.Entry{Agent: "claude", SourcePath: "/synthetic", NativeSessionID: "synthetic"}
	open := func() *automaticProgress {
		t.Helper()
		p, err := newAutomaticProgress(context.Background(), root, automaticMatchingProgressScope(snapshot, attributionRunFlags{}, "codex", "model"), nil, "")
		if err != nil {
			t.Fatal(err)
		}
		p.fingerprints["claude\x00/synthetic"] = "synthetic-source-fingerprint"
		t.Cleanup(p.close)
		return p
	}
	if err := open().commit(map[string]attributionsource.Entry{"synthetic": entry}); err != nil {
		t.Fatal(err)
	}
	snapshot.Repository.HeadSHA = strings.Repeat("b", 40)
	if done, err := open().done(entry); err != nil || !done {
		t.Fatalf("head-only transport replay discarded DB-backed completion: done=%t err=%v", done, err)
	}
}

func automaticProgressRoot(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func automaticProgressFixture(t *testing.T, root string) {
	t.Helper()
	s, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticProgressRecentAndAgedBacklog(t *testing.T) {
	root := automaticProgressRoot(t)
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	allowed := map[string]bool{}
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 35; i++ {
		path := filepath.Join(root, "claude", "projects", "project", fmt.Sprintf("%02d.jsonl", i))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		body := []byte(fmt.Sprintf(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"native-%02d","message":{"role":"user","content":"synthetic"}}`+"\n", i))
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
		stamp := base.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		allowed["claude\x00"+path] = true
	}
	p := &automaticProgress{root: filepath.Join(root, "progress"), context: "scope", fingerprints: map[string]string{}}
	automaticProgressFixture(t, root)
	for key := range allowed {
		p.fingerprints[key] = "fingerprint"
	}
	selected := map[string]bool{"claude": true}
	first, deferred, err := automaticSelectedSourceMapProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, p.done)
	if err != nil || len(first) != 32 || deferred != 3 {
		t.Fatalf("first=%d deferred=%d err=%v", len(first), deferred, err)
	}
	paths := map[string]bool{}
	for _, entry := range first {
		paths[filepath.Base(entry.SourcePath)] = true
	}
	if !paths["00.jsonl"] || !paths["34.jsonl"] || paths["01.jsonl"] {
		t.Fatalf("aged reservation and recent priority: %v", paths)
	}
	if err := p.commit(first); err != nil {
		t.Fatal(err)
	}
	second, deferred, err := automaticSelectedSourceMapProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, p.done)
	if err != nil || len(second) != 3 || deferred != 0 {
		t.Fatalf("same-day next=%d deferred=%d err=%v", len(second), deferred, err)
	}
	if err := p.commit(second); err != nil {
		t.Fatal(err)
	}
	unchanged, _, err := automaticSelectedSourceMapProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, p.done)
	if err != nil || len(unchanged) != 0 {
		t.Fatal("unchanged cohort reselected", err)
	}
	for key := range p.fingerprints {
		p.fingerprints[key] = "changed"
		break
	}
	changed, _, err := automaticSelectedSourceMapProgress(context.Background(), "", 32<<20, selected, 32, allowed, 0, p.done)
	if err != nil || len(changed) != 1 {
		t.Fatalf("changed source must retry: %d %v", len(changed), err)
	}
}

func TestAutomaticProgressSQLiteRollbackAndInterruptedTemp(t *testing.T) {
	root := automaticProgressRoot(t)
	automaticProgressFixture(t, root)
	p := &automaticProgress{root: filepath.Join(root, "progress"), context: "scope", fingerprints: map[string]string{"claude\x00/source": "fingerprint"}}
	e := attributionsource.Entry{Agent: "claude", SourcePath: "/source", NativeSessionID: "native"}
	before, err := os.ReadFile(filepath.Join(root, "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p.root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.root, ".completion-interrupted"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.commit(map[string]attributionsource.Entry{"one": e}); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.done(e); err != nil || !ok {
		t.Fatalf("published marker: %v %v", ok, err)
	}
	name, err := p.name(e)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(name); err != nil || info.Size() != 1 {
		t.Fatalf("final marker: %v %v", info, err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(filepath.Join(root, "activity.sqlite") + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "activity.sqlite"), before, 0600); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.done(e); err != nil || ok {
		t.Fatalf("restored DB must not skip: %v %v", ok, err)
	}
	if err := p.commit(map[string]attributionsource.Entry{"one": e}); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.done(e); err != nil || !ok {
		t.Fatalf("repaired marker: %v %v", ok, err)
	}
}

func TestAutomaticProgressDBOnlyRetryAndZeroLengthFinal(t *testing.T) {
	root := automaticProgressRoot(t)
	automaticProgressFixture(t, root)
	p := &automaticProgress{root: filepath.Join(root, "progress"), context: "scope", fingerprints: map[string]string{"claude\x00/source": "fingerprint"}}
	e := attributionsource.Entry{Agent: "claude", SourcePath: "/source"}
	name, err := p.name(e)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Base(name[:len(name)-len(".done")])
	store, err := activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CommitAutomaticCompletion(context.Background(), marker); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.done(e); err != nil || ok {
		t.Fatalf("DB-only marker skipped file: %v %v", ok, err)
	}
	if err := p.commit(map[string]attributionsource.Entry{"zero-candidate": e}); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.done(e); err != nil || !ok {
		t.Fatalf("zero-candidate retry: %v %v", ok, err)
	}
	if err := os.WriteFile(name, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.done(e); err == nil {
		t.Fatal("zero-length final accepted")
	}
	if err := p.commit(map[string]attributionsource.Entry{"zero-candidate": e}); err == nil {
		t.Fatal("zero-length final repaired silently")
	}
}

func TestAutomaticProgressUnsafeMarkerFailsClosed(t *testing.T) {
	root := automaticProgressRoot(t)
	p := &automaticProgress{root: filepath.Join(root, "progress"), context: "scope", fingerprints: map[string]string{"claude\x00/source": "fingerprint"}}
	automaticProgressFixture(t, root)
	e := attributionsource.Entry{Agent: "claude", SourcePath: "/source", NativeSessionID: "native"}
	if err := p.commit(map[string]attributionsource.Entry{"one": e}); err != nil {
		t.Fatal(err)
	}
	name, err := p.name(e)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.done(e); err == nil {
		t.Fatal("corrupt publication marker accepted")
	}
}

func TestAutomaticProgressOversizedSourceIsDeferred(t *testing.T) {
	root := automaticProgressRoot(t)
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	path := filepath.Join(root, "claude", "projects", "project", "oversized.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, 1<<20+1), 0600); err != nil {
		t.Fatal(err)
	}
	p := &automaticProgress{root: filepath.Join(root, "progress"), context: "scope", fingerprints: map[string]string{"claude\x00" + path: "fingerprint"}}
	got, deferred, err := automaticSelectedSourceMapProgress(context.Background(), "", 32<<20, map[string]bool{"claude": true}, 32, map[string]bool{"claude\x00" + path: true}, 0, p.done)
	if err != nil || len(got) != 0 || deferred != 1 {
		t.Fatalf("oversized must not masquerade as complete: %d %d %v", len(got), deferred, err)
	}
}

func TestAutomaticProgressSameDayPublicationAndFailure(t *testing.T) {
	root := automaticProgressRoot(t)
	t.Setenv("CODEX_HOME", filepath.Join(root, "absent-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("OPENCODE_DATA_DIR", filepath.Join(root, "absent-opencode"))
	line := []byte(`{"type":"user","timestamp":"2026-12-01T10:00:00Z","sessionId":"native","message":{"role":"user","content":"synthetic"}}` + "\n")
	allowed := map[string]bool{}
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(root, "claude", "projects", "project", name+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, line, 0600); err != nil {
			t.Fatal(err)
		}
		allowed["claude\x00"+path] = true
	}
	p := &automaticProgress{root: filepath.Join(root, "progress"), context: "scope", fingerprints: map[string]string{}}
	automaticProgressFixture(t, root)
	for key := range allowed {
		p.fingerprints[key] = "fingerprint"
	}
	selectOne := func() (map[string]attributionsource.Entry, int, error) {
		return automaticSelectedSourceMapProgress(context.Background(), "", 32<<20, map[string]bool{"claude": true}, 1, allowed, 0, p.done)
	}
	first, deferred, err := selectOne()
	if err != nil || len(first) != 1 || deferred != 2 {
		t.Fatalf("first %d %d %v", len(first), deferred, err)
	}
	retry, _, err := selectOne()
	if err != nil || len(retry) != 1 {
		t.Fatal("failure must retain first source", err)
	}
	if err := p.commit(first); err != nil {
		t.Fatal(err)
	}
	next, deferred, err := selectOne()
	if err != nil || len(next) != 1 || deferred != 1 {
		t.Fatalf("same-day backlog %d %d %v", len(next), deferred, err)
	}
	for id := range first {
		if _, ok := next[id]; ok {
			t.Fatal("published source selected twice")
		}
	}
	if err := p.commit(next); err != nil {
		t.Fatal(err)
	}
	third, _, err := selectOne()
	if err != nil || len(third) != 1 {
		t.Fatal(err)
	}
	if err := p.commit(third); err != nil {
		t.Fatal(err)
	}
	unchanged, deferred, err := selectOne()
	if err != nil || len(unchanged) != 0 || deferred != 0 {
		t.Fatalf("unchanged count=%d deferred=%d err=%v", len(unchanged), deferred, err)
	}
}

func TestInitialInventoryIsolatesGrowingCodexSource(t *testing.T) {
	ctx := context.Background()
	root := automaticProgressRoot(t)
	store, e := activitystore.Open(ctx, activitystore.Options{ConfigDir: root, DBPath: filepath.Join(root, "activity.sqlite")})
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	allowed := map[string]bool{}
	for _, name := range []string{"growing", "stable"} {
		path := filepath.Join(root, name)
		if e := os.WriteFile(path, []byte("{\"type\":\"session_meta\",\"payload\":{\"id\":\""+name+"\"}}\n"), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "codex", Type: "jsonl", Path: path}); e != nil {
			t.Fatal(e)
		}
		allowed["codex\x00"+path] = true
	}
	f, e := os.OpenFile(filepath.Join(root, "growing"), os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	f.WriteString("{}\n")
	f.Close()
	skipped := 0
	p, e := automaticInventory(ctx, root, "scope", allowed, "", func(id string) { skipped++ })
	if e != nil {
		t.Fatal(e)
	}
	defer p.close()
	stable := "codex\x00" + filepath.Join(root, "stable")
	if skipped != 1 || len(allowed) != 1 || !allowed[stable] || len(p.sourceInputs) != 1 || p.sourceInputs[stable] == "" {
		t.Fatal("lost stable peer")
	}
	d := dailyRun{dailyHealth: dailyHealth{Matching: time.Now().UnixMilli()}, Groups: map[string]dailyMatch{"codex": {Reason: "source_selection_changed"}}, interval: 15 * time.Minute}
	if !d.due(time.Now()) {
		t.Fatal("selection failure lost until next interval")
	}
}
