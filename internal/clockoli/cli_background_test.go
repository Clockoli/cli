package clockoli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
)

func TestBackgroundRecoversWithoutRebillingEarly(t *testing.T) {
	dir := t.TempDir()
	var run dailyRun
	run.root = dir
	run.interval = 15 * time.Minute
	now := time.Now()
	if !run.due(now) {
		t.Fatal("first match skipped")
	}
	run.Phase = "partial"
	run.Matching = now.UnixMilli()
	if err := run.persist(); err != nil {
		t.Fatal(err)
	}
	restarted := dailyRun{root: dir, interval: run.interval}
	if err := restarted.read(); err != nil || restarted.due(now.Add(5*time.Minute)) || !restarted.due(now.Add(16*time.Minute)) {
		t.Fatal("lost schedule", err)
	}
	restarted.Phase = "waiting"
	if !restarted.due(now.Add(6 * time.Minute)) {
		t.Fatal("offline work must resume on next wake")
	}
}
func TestBackgroundLockReleasedAfterExit(t *testing.T) {
	dir := t.TempDir()
	l, err := lockSync(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = lockSync(dir); err == nil {
		t.Fatal("overlapping sync")
	}
	l.Close()
	next, err := lockSync(dir)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
	dir = t.TempDir()
	if err = os.Symlink("missing", filepath.Join(dir, "sync.lock")); err != nil {
		t.Fatal(err)
	}
	if _, err = lockSync(dir); err == nil {
		t.Fatal("followed symlink")
	}
}
func TestBackgroundPlistIsExplicitAndEscaped(t *testing.T) {
	v := backgroundPlist("/private/a&b", "/private/x<y/bridge", "/bin", 5*time.Minute, 15*time.Minute)
	for _, word := range []string{"a&amp;b", "<key>WorkingDirectory</key><string>/private</string>", "x&lt;y", "StartInterval", "300", "15m0s", "RunAtLoad", "tick"} {
		if !strings.Contains(v, word) {
			t.Fatal(word)
		}
	}
	if strings.Contains(v, "consent-history") {
		t.Fatal("must not grant consent")
	}
}

func TestBackgroundWaitsForChromeAndKeepsCollection(t *testing.T) {
	home := t.TempDir()
	for key, sub := range map[string]string{"HOME": "", "USERPROFILE": "", "APPDATA": "config", "XDG_CONFIG_HOME": "config", "XDG_DATA_HOME": "data", "CODEX_HOME": "codex", "CLAUDE_CONFIG_DIR": "claude", "HERMES_HOME": "hermes", "OPENCODE_HOME": "opencode", "CLOCKOLI_BRIDGE_DIR": "absent/bridge"} {
		t.Setenv(key, filepath.Join(home, sub))
	}
	consent, _ := attributionConsentPath()
	dir := filepath.Join(home, "codex", "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "local.jsonl")
	// Model an append even when the two ticks straddle a second boundary.
	// Reformatting the first record with a new timestamp rewrites its prefix.
	stamp := time.Now().UTC().Add(-time.Second).Format(time.RFC3339)
	write := func(n int) {
		text := "{\"type\":\"session_meta\",\"payload\":{\"id\":\"test\"}}\n"
		text += strings.Repeat("{\"type\":\"response_item\",\"timestamp\":\""+stamp+"\",\"payload\":{\"type\":\"message\",\"role\":\"user\",\"content\":[]}}\n", n)
		if e := os.WriteFile(file, []byte(text), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write(1)
	run := func() int { var b strings.Builder; return Run([]string{"attribution", "background", "tick"}, &b, &b) }
	if run() == 0 {
		t.Fatal("silent consent")
	}
	if _, e := attributionHistoryConsent(consent, true); e != nil {
		t.Fatal(e)
	}
	for i := 1; i <= 2; i++ {
		if run() != 1 {
			t.Fatal("unavailable browser")
		}
		r := dailyRun{root: filepath.Dir(consent)}
		if err := r.read(); err != nil || r.Collection == 0 || len(r.Sources) != 4 || !r.ResponsesReady || r.Phase != "waiting" || !r.Retry || r.Publication != 0 || r.Matching != 0 {
			t.Fatalf("lost restart progress %+v: %v", r, err)
		}
		s, e := activitystore.OpenExisting(context.Background(), activitystore.Options{})
		if e != nil {
			t.Fatal(e)
		}
		summary, e := s.Summary(context.Background())
		s.Close()
		if e != nil || summary.Observations != int64(i) {
			t.Fatalf("missed collection %+v %v", summary, e)
		}
		write(i + 1)
	}
}

func TestBackgroundGroupsPartitionAllEligibleAgents(t *testing.T) {
	d := dailyRun{root: t.TempDir()}
	visits := map[string]int{}
	ok := d.runGroups(map[string]bool{"codex": true, "hermes": true, "claude": true, "opencode": true}, 3, func(agent string) (dailyMatch, int) {
		visits[agent]++
		if agent == "codex" {
			return dailyMatch{State: "partial"}, 1
		}
		if agent == "hermes" {
			n := 1
			return dailyMatch{Calls: &n, Cases: 18, Withheld: 1, Published: 17}, 0
		}
		return dailyMatch{Calls: new(int)}, 0
	})
	if !ok || len(visits) != 4 || d.Calls != nil || d.Deferred != nil || d.Cases != 18 || d.Published != 17 || !d.Partial || d.Withheld != 1 {
		t.Fatal("partial pass misreported", d)
	}
	for _, n := range visits {
		if n != 1 {
			t.Fatal("retried")
		}
	}
	if !d.runGroups(map[string]bool{"codex": true}, 0, func(agent string) (dailyMatch, int) { return dailyMatch{Calls: new(int)}, 0 }) || d.Calls == nil || *d.Calls != 0 || d.Cases != 0 || d.Published != 0 || d.Partial {
		t.Fatal("idle replay")
	}
}

func TestDailyCatchUpAfterBrowserWait(t *testing.T) {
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
	path := filepath.Join(dir, "local.jsonl")
	meta := "{\"type\":\"session_meta\",\"payload\":{\"id\":\"test\"}}\n"
	line := "{\"type\":\"response_item\",\"timestamp\":\"2026-10-01T10:00:00Z\",\"payload\":{\"type\":\"message\",\"role\":\"user\",\"content\":[]}}\n"
	if e := os.WriteFile(path, []byte(meta+line), 0600); e != nil {
		t.Fatal(e)
	}
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	w := activityWindow{start, start.Add(24 * time.Hour)}
	var out strings.Builder
	if runPersistentCollect([]string{"collect", "--activity-start-utc", start.Format(time.RFC3339), "--activity-end-utc", w.End.Format(time.RFC3339)}, &out, &out) != 0 {
		t.Fatal(out.String())
	}
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteString(line); e != nil {
		t.Fatal(e)
	}
	f.Close()
	r := collectionReport{Harnesses: []collectionHarness{{Harness: "codex", State: "complete", Sources: 1}}}
	if n := catchUpAppends(context.Background(), "codex", w, &r); n != 1 || r.Harnesses[0].Observations != 1 {
		t.Fatalf("missed append %d %+v", n, r)
	}
	if n := catchUpAppends(context.Background(), "codex", w, &r); n != 0 || r.Harnesses[0].Observations != 1 {
		t.Fatal("repeated append")
	}
}
