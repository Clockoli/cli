package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestEnrichUsesCollectedSourcesWithoutReparsingUsage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("USERPROFILE", root)
	codexHome := filepath.Join(root, "codex")
	t.Setenv("CODEX_HOME", codexHome)
	path := filepath.Join(codexHome, "sessions", "2026", "11", "29", "synthetic.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const native = "synthetic-session"
	const first = `{"type":"session_meta","timestamp":"2026-11-29T09:00:00Z","payload":{"id":"synthetic-session","git":{"repository_url":"git@github.com:acme/project.git","branch":"issue/1"}}}` + "\n"
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(root, "private", "activity.sqlite")
	store, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Dir(db), DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.SourceID("codex", "jsonl", canonical)
	if err != nil {
		t.Fatal(err)
	}
	read, err := ai.ReadClockoliJSONLSource(context.Background(), canonical, ai.ClockoliJSONLCursor{}, func(int64, bool, []byte) error { return nil })
	if err != nil || read.Partial || read.Cursor.SourceID == "" {
		t.Fatalf("real cursor fixture failed: %#v %v", read, err)
	}
	session := store.ScopedID("session", "codex", native)
	stamp := time.Date(2026, 11, 29, 9, 15, 0, 0, time.UTC).UnixMilli()
	obs := store.ScopedID("observation", source, "synthetic", "message", "user")
	if err := store.Apply(context.Background(), activitystore.Batch{
		Source:       activitystore.Source{ID: source, Harness: "codex", Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Offset: read.Cursor.Offset, SourceSize: read.Cursor.SourceSize, Fingerprint: read.Cursor.PrefixSHA256, SourceIdentity: read.Cursor.SourceID, Status: "complete"}},
		Sessions:     []activitystore.Session{{ID: session}},
		Observations: []activitystore.Observation{{ID: obs, SessionID: session, Kind: "message", Role: "user", TimestampMS: stamp}},
		Outcome:      activitystore.ScanOutcome{Status: "complete"},
	}); err != nil {
		t.Fatal(err)
	}
	entry := activitystore.TimeEntryInput{RecordID: "synthetic-record", TaskKind: "github_issue", TaskID: "url:https://github.com/acme/project/issues/1", TaskURL: "https://github.com/acme/project/issues/1", Repository: "acme/project", UpdatedAt: "2026-11-29T09:00:00Z", StartMS: stamp - 1000, EndMS: stamp + 1000}
	if _, err := store.ImportTime(context.Background(), "github:synthetic", "human", "user", []activitystore.TimeEntryInput{entry}, true); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	run := func(wantCode int) timeEnrichmentReport {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := Run([]string{"enrich", "--db", db, "--days", "30", "--at", "2026-11-30T21:07:00Z", "--limit", "1"}, &out, &errOut); code != wantCode {
			t.Fatalf("enrich code=%d want=%d stdout=%s stderr=%s", code, wantCode, out.String(), errOut.String())
		}
		if strings.Contains(out.String()+errOut.String(), root) || strings.Contains(out.String()+errOut.String(), native) || strings.Contains(out.String()+errOut.String(), "acme/project") {
			t.Fatal("enrichment leaked source metadata")
		}
		var report timeEnrichmentReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	originalInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	rewritten := strings.Replace(first, "acme/project", "evil/project", 1)
	if len(rewritten) != len(first) {
		t.Fatal("same-size rewrite fixture invalid")
	}
	if err := os.WriteFile(path, []byte(rewritten), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, originalInfo.ModTime(), originalInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	if unsafe := run(1); unsafe.State != "partial" || unsafe.ErrorCode != "metadata" || unsafe.Enriched != 0 || unsafe.Failed != 1 || unsafe.Remaining != 1 {
		t.Fatalf("same-size first-line rewrite accepted: %+v", unsafe)
	}
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	firstReport := run(0)
	if firstReport.State != "complete" || firstReport.Enriched != 1 || firstReport.Remaining != 0 {
		t.Fatalf("initial enrichment: %+v", firstReport)
	}
	if second := run(0); second.State != "complete" || second.Enriched != 0 || second.Remaining != 0 {
		t.Fatalf("unchanged metadata reprocessed: %+v", second)
	}
	store, err = activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: filepath.Dir(db), DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		r, err := store.ReconcileTime(context.Background(), stamp-1000, stamp+1000, 10)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Partial {
			break
		}
	}
	x, err := store.ExplainTime(context.Background(), obs)
	if err != nil || len(x.Candidates) != 1 || x.Candidates[0].Method != "repository_branch_issue" || x.Status != "unmatched" {
		t.Fatalf("branch evidence incorrectly assigned: %+v %v", x, err)
	}
	store.Close()
	badPath := filepath.Join(filepath.Dir(path), "synthetic-bad.jsonl")
	if err := os.WriteFile(badPath, []byte("not-json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	badPath, err = filepath.EvalSymlinks(badPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err = activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: filepath.Dir(db), DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	badSource, err := store.SourceID("codex", "jsonl", badPath)
	if err != nil {
		t.Fatal(err)
	}
	badSession := store.ScopedID("session", "codex", "bad-synthetic-session")
	if err := store.Apply(context.Background(), activitystore.Batch{
		Source:       activitystore.Source{ID: badSource, Harness: "codex", Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Offset: 9, SourceSize: 9, Fingerprint: strings.Repeat("b", 64), Status: "complete"}},
		Sessions:     []activitystore.Session{{ID: badSession}},
		Observations: []activitystore.Observation{{ID: store.ScopedID("observation", badSource, "synthetic"), SessionID: badSession, Kind: "message", TimestampMS: stamp}},
		Outcome:      activitystore.ScanOutcome{Status: "complete"},
	}); err != nil {
		t.Fatal(err)
	}
	store.Close()
	if partial := run(1); partial.State != "partial" || partial.Failed != 1 || partial.Remaining != 1 || partial.Enriched != 0 || partial.ErrorCode != "metadata" {
		t.Fatalf("malformed structured metadata silently completed: %+v", partial)
	}
	const repaired = `{"type":"session_meta","timestamp":"2026-11-29T09:00:00Z","payload":{"id":"bad-synthetic-session"}}` + "\n"
	if err := os.WriteFile(badPath, []byte(repaired), 0600); err != nil {
		t.Fatal(err)
	}
	store, err = activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: filepath.Dir(db), DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	old, present, err := store.Cursor(context.Background(), badSource)
	if err != nil || !present {
		t.Fatalf("missing synthetic source cursor: %v", err)
	}
	next := old
	next.Generation++
	repairedRead, err := ai.ReadClockoliJSONLSource(context.Background(), badPath, ai.ClockoliJSONLCursor{}, func(int64, bool, []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	next.Offset, next.SourceSize = repairedRead.Cursor.Offset, repairedRead.Cursor.SourceSize
	next.Fingerprint, next.SourceIdentity = repairedRead.Cursor.PrefixSHA256, repairedRead.Cursor.SourceID
	if err := store.Apply(context.Background(), activitystore.Batch{
		Source:       activitystore.Source{ID: badSource, Harness: "codex", Type: "jsonl", CursorState: next},
		Expected:     &old,
		Replace:      true,
		Sessions:     []activitystore.Session{{ID: badSession}},
		Observations: []activitystore.Observation{{ID: store.ScopedID("observation", badSource, "synthetic"), SessionID: badSession, Kind: "message", TimestampMS: stamp}},
		Outcome:      activitystore.ScanOutcome{Status: "complete"},
	}); err != nil {
		t.Fatal(err)
	}
	store.Close()
	if recovered := run(0); recovered.State != "complete" || recovered.Enriched != 1 || recovered.NoRepository != 1 {
		t.Fatalf("targeted metadata retry failed: %+v", recovered)
	}
	store, err = activitystore.OpenExistingWritable(context.Background(), activitystore.Options{ConfigDir: filepath.Dir(db), DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"z-one", "z-two"} {
		p := filepath.Join(filepath.Dir(path), name+".jsonl")
		metadata := strings.Replace(first, native, name, 1)
		if err := os.WriteFile(p, []byte(metadata), 0600); err != nil {
			t.Fatal(err)
		}
		p, err = filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		id, err := store.SourceID("codex", "jsonl", p)
		if err != nil {
			t.Fatal(err)
		}
		read, err := ai.ReadClockoliJSONLSource(context.Background(), p, ai.ClockoliJSONLCursor{}, func(int64, bool, []byte) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		sessionID := store.ScopedID("session", "codex", name)
		if err := store.Apply(context.Background(), activitystore.Batch{
			Source:       activitystore.Source{ID: id, Harness: "codex", Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Offset: read.Cursor.Offset, SourceSize: read.Cursor.SourceSize, Fingerprint: read.Cursor.PrefixSHA256, SourceIdentity: read.Cursor.SourceID, Status: "complete"}},
			Sessions:     []activitystore.Session{{ID: sessionID}},
			Observations: []activitystore.Observation{{ID: store.ScopedID("observation", id, "synthetic"), SessionID: sessionID, Kind: "message", TimestampMS: stamp}},
			Outcome:      activitystore.ScanOutcome{Status: "complete"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if partial := run(1); partial.State != "partial" || partial.ErrorCode != "budget" || partial.Enriched != 1 || partial.Remaining != 1 {
		t.Fatalf("source limit silently completed: %+v", partial)
	}
}

func TestEnrichHelpAndInvalidArgs(t *testing.T) {
	var out, errOut bytes.Buffer
	if Run([]string{"help", "diagnostics"}, &out, &errOut) != 0 || !strings.Contains(out.String(), "clockoli enrich") {
		t.Fatal("enrichment command omitted from help")
	}
	out.Reset()
	errOut.Reset()
	if Run([]string{"enrich", "--help"}, &out, &errOut) != 0 || !strings.Contains(out.String(), "--limit bounds relevant source metadata reads") || errOut.Len() != 0 {
		t.Fatal("enrich --help must succeed without discovering sources")
	}
	for _, args := range [][]string{{"enrich", "--limit", "0"}, {"enrich", "--days", "0"}, {"enrich", "--at", "bad"}} {
		out.Reset()
		errOut.Reset()
		if Run(args, &out, &errOut) != 2 {
			t.Fatalf("invalid enrichment arguments accepted: %v", args)
		}
	}
}

func TestEnrichCancelledDiscoveryDoesNotClaimComplete(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errOut bytes.Buffer
	if code := runTimeEnrichmentWithContext(ctx, []string{"enrich"}, &out, &errOut); code != 1 {
		t.Fatalf("cancelled discovery exit=%d stderr=%s", code, errOut.String())
	}
	var report timeEnrichmentReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.State != "partial" || report.ErrorCode != "discovery" {
		t.Fatalf("cancelled discovery reported success: %+v %v", report, err)
	}
}
