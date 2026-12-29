package clockoli

import (
	"context"
	"database/sql"
	"github.com/Clockoli/cli/pkg/ai"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBackgroundCadenceAndPrivateCosts(t *testing.T) {
	now := time.Now()
	d := dailyRun{ScheduledMatch: now.Add(-16 * time.Minute).UnixMilli(), dailyHealth: dailyHealth{Matching: now.Add(-12 * time.Minute).UnixMilli()}, interval: 15 * time.Minute}
	if !d.due(now) {
		t.Fatal("provider time extended cadence")
	}
	dir := t.TempDir()
	cached := int64(40)
	c := syncCall{Start: 10, End: 50, Submitted: 3, Resolved: 3, Assigned: 2, Wire: "abc", Input: 100, Output: 4, Cached: &cached}
	op := syncOperation{Started: now.UnixMilli(), Collected: now.UnixMilli() + 50, Calls: []syncCall{c, c, {Wire: "uncertain"}}}
	if e := op.save(dir); e != nil {
		t.Fatal(e)
	}
	stats := readOperations(dir, now)
	if stats.CollectionMS != 50 || stats.ProviderCalls != 2 || stats.IncompleteCalls != 1 || stats.InputTokens != 200 || stats.CachedInputTokens != 80 || stats.OutputTokens != 8 || stats.Resolved != 6 || stats.Assigned != 4 || stats.RepeatedWires != 1 {
		t.Fatalf("wrong stats: %+v", stats)
	}
}

// Use a private parser fixture only. No discovery, provider or work ledger.
func TestMapOversizedToolResumeAndIntegrity(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("physical version support required")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fixture.jsonl")
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	meta := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"native"}}` + "\n"
	user := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"private context"}]}}` + "\n"
	tool := `{"timestamp":"2026-01-01T00:00:00Z","type":"response_item","payload":{"type":"function_call_output","output":"`
	f.WriteString(meta)
	block := strings.Repeat("x", 1<<20)
	for range 2 {
		f.WriteString(tool)
		for range 33 {
			if _, e = f.WriteString(block); e != nil {
				t.Fatal(e)
			}
		}
		f.WriteString("\"}}\n")
	}
	offset, _ := f.Seek(0, 1)
	f.WriteString(user)
	f.Close()
	src := ai.LocalActivitySource{Path: path, Harness: "codex", Type: "jsonl"}
	advance := func() {
		t.Helper()
		remaining := int64(1 << 30)
		for range 12 {
			st, _ := os.Stat(path)
			entry, partial, err := automaticMapReadIncrement(context.Background(), root, src, st, &remaining)
			if err != nil {
				t.Fatal(err)
			}
			if !partial && entry.NativeSessionID == "native" {
				return
			}
		}
		t.Fatal("map stalled")
	}
	advance()
	state := automaticMapStatePath(root, "codex\x00"+path)
	raw, _ := os.ReadFile(state)
	if strings.Contains(string(raw), "private context") {
		t.Fatal("stored user content")
	}
	file, _ := os.Open(path)
	defer file.Close()
	reader := ai.IndexedCodex(file, false)
	if reader == nil {
		t.Fatal("missing verified index")
	}
	reader.Next()
	n, at, line, err := reader.Next()
	if n != 4 || at != offset || string(line) != user || err != nil {
		t.Fatal("lost native locator")
	}
	var saved automaticMapCheckpoint
	if err = automaticMapLoad(state, &saved); err != nil {
		t.Fatal(err)
	}
	saved.Index.Locations[1][1]++
	if err = automaticMapSave(root, state, saved); err != nil {
		t.Fatal(err)
	}
	advance()
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	f.WriteString(user)
	f.Close()
	if ai.IndexedCodex(file, false) != nil {
		t.Fatal("stale physical view")
	}
	advance()
	reader = ai.IndexedCodex(file, false)
	if reader == nil {
		t.Fatal("no index after append")
	}
	for _, want := range []int{1, 4, 5} {
		n, _, _, e := reader.Next()
		if e != nil || n != want {
			t.Fatal("bad append index")
		}
	}
}

func TestFreshCompletionScheduleUsesLedgerWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.sqlite")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`create table sources(source_id text,harness text);
 create table observations(source_id text,kind text,timestamp_ms integer,id integer);
 create index idx_observations_time on observations(timestamp_ms,id);
 insert into sources values('fresh','codex'),('active','codex'),('old','codex');
 insert into observations values('fresh','turn_completed',21,1),('active','turn_start',23,2),('old','turn_completed',12,3);`)
	if e != nil {
		t.Fatal(e)
	}
	op := syncOperation{Started: 24, Collected: 25}
	op.completions(path, 20)
	if op.Fresh != 1 || op.fresh["fresh"] != 21 {
		t.Fatal("wrong completion window")
	}
}

func TestLargeMapProgressWithoutChrome(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip()
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	consent, _ := attributionConsentPath()
	if _, e := attributionHistoryConsent(consent, true); e != nil {
		t.Fatal(e)
	}
	if e := attributionPrivateDefaults(consent); e != nil {
		t.Fatal(e)
	}
	dir := filepath.Join(home, "codex", "sessions")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(dir, "large.jsonl")
	f, e := os.Create(file)
	if e != nil {
		t.Fatal(e)
	}
	f.WriteString(`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"native","source":"cli"}}` + "\n")
	block := `{"timestamp":"2026-01-01T00:00:00Z","type":"response_item","payload":{"type":"function_call_output","output":"` + strings.Repeat("x", 1<<20) + `"}}` + "\n"
	for range 33 {
		if _, e = f.WriteString(block); e != nil {
			t.Fatal(e)
		}
	}
	f.WriteString(`{"timestamp":"2026-01-01T00:00:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[]}}` + "\n")
	f.Close()
	var out strings.Builder
	for range 2 {
		if runPersistentCollect([]string{"collect", "--harness", "codex", "--activity-start-utc", "2025-12-31T00:00:00Z", "--activity-end-utc", "2026-01-02T00:00:00Z"}, &out, &out) != 0 {
			t.Fatal(out.String())
		}
	}
	if n := advanceLargeMaps(context.Background(), filepath.Dir(consent)); n != 1 {
		t.Fatalf("offline map count %d", n)
	}
	if n := advanceLargeMaps(context.Background(), filepath.Dir(consent)); n != 0 {
		t.Fatal("unnecessary replay")
	}
}
