package clockoli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestStrategyAutomaticCollectedClaudeAndRestartWithoutRepeatedCall(t *testing.T) {
	ctx := context.Background()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("APPDATA", filepath.Join(home, "config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "absent-codex"))
	t.Setenv("HERMES_HOME", filepath.Join(home, "absent-hermes"))
	t.Setenv("OPENCODE_HOME", filepath.Join(home, "absent-opencode"))
	claude := filepath.Join(home, "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	consent, err := attributionConsentPath()
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err := attributionHistoryConsent(consent, true); err != nil || !allowed {
		t.Fatalf("private consent fixture: %t %v", allowed, err)
	}
	root := filepath.Dir(consent)
	bridge := filepath.Join(filepath.Dir(root), "bridge")
	if err := os.MkdirAll(bridge, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOCKOLI_BRIDGE_DIR", bridge)
	path := filepath.Join(claude, "projects", "fixture", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	body := `{"type":"user","uuid":"u","sessionId":"native-fixture","timestamp":"` + at.Format(time.RFC3339) + `","message":{"role":"user","content":"Prepare release notes"}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	collected, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path})
	if err != nil || collected.Status != "complete" {
		t.Fatalf("native collection: %+v %v", collected, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: "human", ActorID: "github:123", TaskKind: "manual", TaskID: "release", Title: "Release notes", StartUTC: at.Add(-2 * time.Hour), EndUTC: at.Add(-time.Minute), KnownMS: at.Add(-2 * time.Hour).UnixMilli()}
	transport := clockolitime.TransportSnapshot{Directory: filepath.Join(bridge, strings.Repeat("b", 32)), Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}}, Repository: clockolitime.RepositoryScope{ID: 42, Branch: "clockoli/users/alice", StorageLogin: "alice", HeadSHA: strings.Repeat("a", 40)}, Actors: []clockolitime.TransportActor{{Kind: "human", ID: "github:123", Name: "alice"}}}
	report := collectionReport{State: "complete", Harnesses: []collectionHarness{{Harness: "claude", State: "complete", Sources: 1}}}
	// Begin an assistant record after collection and complete it during
	// inference. Neither part is part of the prepared packet's cursor.
	final := at.Add(3 * time.Minute)
	response := `{"type":"assistant","uuid":"a","parentUuid":"u","sessionId":"native-fixture","timestamp":"` + final.Format(time.RFC3339) + `","message":{"id":"response","model":"claude-opus-4","role":"assistant","stop_reason":"end_turn","usage":{"input_tokens":12,"cache_read_input_tokens":3,"output_tokens":5}}}` + "\n"
	appendNative := func(data string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(data); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	appendNative(response[:len(response)/2])
	runner := &inertStrategyRunner{beforeReturn: func() { appendNative(response[len(response)/2:]) }}
	selected := map[string]bool{"claude": true}
	d := &dailyRun{root: root, contextDepth: 2, reviewAfter: 72 * time.Hour}
	var output bytes.Buffer
	if code := strategyBackgroundMatch(ctx, d, transport, root, report, selected, 0, nil, activityWindow{Start: at.Add(-24 * time.Hour), End: at.Add(24 * time.Hour)}, "synthetic-model", runner, &output, &output); code != 0 || d.Calls == nil || *d.Calls != 1 || d.Published != 1 || runner.calls != 1 {
		t.Fatalf("automatic first pass: code=%d calls=%v published=%d runner=%d output=%s", code, d.Calls, d.Published, runner.calls, output.String())
	}
	if _, err := os.Stat(filepath.Join(bridge, clockolitime.CalendarFile)); err != nil {
		t.Fatalf("calendar publication: %v", err)
	}
	if err := d.persist(); err != nil {
		t.Fatal(err)
	}
	// The assistant completion arrives after attribution. A collection-only
	// wake must expose its measured duration and tokens without inference.
	store, err = activitystore.OpenExistingWritable(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path})
	if err != nil || updated.UsageEvents != 1 {
		t.Fatalf("resource-only collection: %+v %v", updated, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	changed := collectionReport{State: "complete", Harnesses: []collectionHarness{{Harness: "claude", State: "complete", Sources: 1, UsageEvents: 1}}}
	if !strategyCollectionChanged(changed.Harnesses, report.Harnesses) {
		t.Fatal("resource-only source change not detected")
	}
	d.PublishPending = true
	wrong := transport
	wrong.Repository.ID++
	strategyPublishCollectedAt(d, changed, wrong)
	if !d.PublishPending {
		t.Fatal("failed bridge scope erased pending publication")
	}
	strategyPublishCollectedAt(d, changed, transport)
	if d.Publication == 0 || d.PublishPending || runner.calls != 1 {
		t.Fatalf("resource-only calendar update: publication=%d calls=%d", d.Publication, runner.calls)
	}
	calendar, err := os.ReadFile(filepath.Join(bridge, clockolitime.CalendarFile))
	if err != nil || !bytes.Contains(calendar, []byte(`"tokens":20`)) || !bytes.Contains(calendar, []byte(`"duration":180000`)) {
		t.Fatalf("new native resources missing from calendar: %v %s", err, calendar)
	}
	restarted := &dailyRun{root: root, contextDepth: 2, reviewAfter: 72 * time.Hour}
	if err := restarted.read(); err != nil || restarted.Engine != "strategy-d" {
		t.Fatalf("restart state: %+v %v", restarted, err)
	}
	second, deferred, err := strategyAutomaticPass(ctx, transport, root, report, selected, time.Now().UTC().Add(time.Minute), 2, 72*time.Hour, "synthetic-model", runner)
	if err != nil || deferred != 0 || second.Calls != 0 || second.Reused != 1 || runner.calls != 1 {
		t.Fatalf("unchanged restart: %+v deferred=%d calls=%d err=%v", second, deferred, runner.calls, err)
	}
	store, err = activitystore.OpenExistingWritable(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	unchanged, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path})
	if err != nil || unchanged.Observations != 0 || unchanged.UsageEvents != 0 {
		t.Fatalf("unchanged collector work: %+v %v", unchanged, err)
	}
	nextUser := `{"type":"user","uuid":"u2","parentUuid":"a","sessionId":"native-fixture","timestamp":"` + at.Add(4*time.Minute).Format(time.RFC3339) + `","message":{"role":"user","content":"Plan a personal errand"}}` + "\n"
	appendNative(nextUser)
	appendNative(`{"type":"assistant"`)
	if _, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}); err != nil {
		t.Fatalf("second verified append: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	strategyPublishCollectedAt(restarted, changed, transport)
	calendar, err = os.ReadFile(filepath.Join(bridge, clockolitime.CalendarFile))
	if err != nil || !bytes.Contains(calendar, []byte(`"tokens":20`)) || runner.calls != 1 {
		t.Fatalf("new user append invalidated prior resources: %v %s", err, calendar)
	}
	store, err = activitystore.OpenExistingWritable(ctx, activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if err != nil {
		t.Fatal(err)
	}
	// Replacing an already verified instruction must revoke its assignment;
	// append proof applies only to an unchanged authenticated prefix.
	replaced := strings.Replace(body, "Prepare release notes", "Personal errand", 1) + response
	if err := os.WriteFile(path, []byte(replaced), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := activitycollect.Collect(ctx, store, ai.LocalActivitySource{Harness: "claude", Type: "jsonl", Path: path}); err != nil {
		t.Fatalf("native replacement: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	strategyPublishCollectedAt(restarted, changed, transport)
	calendar, err = os.ReadFile(filepath.Join(bridge, clockolitime.CalendarFile))
	if err != nil || bytes.Contains(calendar, []byte(`"tokens":20`)) {
		t.Fatalf("replaced native evidence retained old resources: %v %s", err, calendar)
	}
}

func TestBackgroundConfigurationUsesSessionMatchingByDefault(t *testing.T) {
	ordinary := backgroundPlist("/private/clockoli", "", "/bin", 3*time.Minute, 30*time.Minute)
	if strings.Contains(ordinary, "--strategy-d") || !strings.Contains(ordinary, "<integer>180</integer>") || !strings.Contains(ordinary, "30m0s") {
		t.Fatal("ordinary schedule contains an algorithm selector or wrong interval")
	}
	advanced := backgroundPlist("/private/clockoli", "", "/bin", 3*time.Minute, 30*time.Minute, "--context-depth", "5", "--review-after", "96h0m0s")
	for _, expected := range []string{"--context-depth", "96h0m0s", "<integer>180</integer>", "30m0s"} {
		if !strings.Contains(advanced, expected) {
			t.Fatalf("missing scheduler configuration %s", expected)
		}
	}
}
