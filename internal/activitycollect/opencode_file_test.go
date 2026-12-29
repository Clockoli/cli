package activitycollect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func TestOpenCodeFileCursorFailureAndIdentity(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, "private")
	s, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Join(private, "config"), DBPath: filepath.Join(private, "activity.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	src := ai.LocalActivitySource{Harness: "opencode", Type: "json", Path: filepath.Join(root, "msg_fixture.json")}
	body := `{"id":"msg_fixture","sessionID":"ses_fixture","role":"assistant","time":{"created":1795600000000},"tokens":{"input":3}}`
	if err := os.WriteFile(src.Path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	read, err := ai.ReadLocalOpenCodeFile(context.Background(), src, ai.ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	first, err := CollectOpenCodeFile(context.Background(), s, src)
	if err != nil || first.Observations != 1 || first.UsageEvents != 1 {
		t.Fatalf("first %+v %v", first, err)
	}
	id, _ := s.SourceID(src.Harness, src.Type, src.Path)
	initial, ok, err := s.Cursor(context.Background(), id)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if initial.Offset != read.Cursor.Offset || initial.SourceSize != read.Cursor.SourceSize || initial.SourceIdentity != s.ScopedID("opencode-file-identity", read.Cursor.SourceID) || initial.Fingerprint != s.ScopedID("opencode-file-content", read.Cursor.PrefixSHA256) {
		t.Fatal("cursor disclosed unkeyed digest or lost file position")
	}
	again, err := CollectOpenCodeFile(context.Background(), s, src)
	if err != nil || again.Observations != 0 || again.UsageEvents != 0 || openCodeCursor(t, s, src).Generation != initial.Generation {
		t.Fatalf("unchanged %+v %v", again, err)
	}
	if err := os.WriteFile(src.Path, []byte(`{"id":"msg_fixture","sessionID":"ses_fixture","role":"tool","time":{"created":1795600000000}}`), 0600); err != nil {
		t.Fatal(err)
	}
	failed, err := CollectOpenCodeFile(context.Background(), s, src)
	if err == nil || failed.Status != "partial" || failed.Observations != 0 || strings.Contains(err.Error(), src.Path) {
		t.Fatalf("failed %+v %v", failed, err)
	}
	partial := openCodeCursor(t, s, src)
	if partial.Generation != initial.Generation || partial.Offset != initial.Offset || partial.Fingerprint != initial.Fingerprint || partial.SourceIdentity != initial.SourceIdentity || partial.Status != "partial" || summary(t, s).Observations != 1 {
		t.Fatal("incomplete read destroyed prior generation")
	}
	if err := os.WriteFile(src.Path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	recovered, err := CollectOpenCodeFile(context.Background(), s, src)
	if err != nil || recovered.Status != "complete" || recovered.Observations != 0 || summary(t, s).UsageEvents != 1 {
		t.Fatalf("recovered %+v %v", recovered, err)
	}
	if err := os.WriteFile(src.Path, []byte(strings.Replace(body, `"input":3`, `"input":9`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := CollectOpenCodeFile(context.Background(), s, src)
	if err != nil || changed.Observations != 1 || changed.UsageEvents != 1 || summary(t, s).Observations != 1 || summary(t, s).UsageEvents != 1 || openCodeCursor(t, s, src).Generation != initial.Generation+1 {
		t.Fatalf("replacement %+v %v", changed, err)
	}
	reader := func(context.Context, ai.LocalActivitySource, ai.ClockoliJSONLCursor) (ai.LocalActivityRead, error) {
		return ai.LocalActivityRead{Partial: true, Records: read.Records, Cursor: read.Cursor}, errors.New("/private/secret")
	}
	bad, err := collectOpenCodeFileWithReader(context.Background(), s, src, reader)
	if err == nil || bad.Status != "partial" || strings.Contains(err.Error(), "/private/secret") || summary(t, s).Observations != 1 {
		t.Fatal("failed reader published provisional metadata")
	}
}

func TestOpenCodeFileFutureBecomesEligibleWithoutFileChange(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, "private")
	s, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Join(private, "config"), DBPath: filepath.Join(private, "activity.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	src := ai.LocalActivitySource{Harness: "opencode", Type: "json", Path: filepath.Join(root, "msg_future.json")}
	body := []byte(`{"id":"msg_future","sessionID":"ses_fixture","role":"assistant","time":{"created":1796950800000},"tokens":{"input":3}}`)
	if err := os.WriteFile(src.Path, body, 0600); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	first, err := CollectOpenCodeFileDateRange(context.Background(), s, src, start, end)
	if err != nil || first.Status != "partial" || summary(t, s).Observations != 0 {
		t.Fatalf("future record must remain retryable: %+v %v", first, err)
	}
	initial := openCodeCursor(t, s, src)
	if initial.Status != "partial" || initial.Offset == initial.SourceSize {
		t.Fatalf("future record was marked complete: %+v", initial)
	}
	second, err := CollectOpenCodeFileDateRange(context.Background(), s, src, start, end.Add(24*time.Hour))
	if err != nil || second.Status != "complete" || second.Observations != 1 || second.UsageEvents != 1 || summary(t, s).Observations != 1 {
		t.Fatalf("unchanged file lost newly eligible evidence: %+v %v", second, err)
	}
	complete := openCodeCursor(t, s, src)
	if complete.Generation <= initial.Generation || complete.Offset != complete.SourceSize {
		t.Fatalf("cursor not completed: %+v", complete)
	}
	third, err := CollectOpenCodeFileDateRange(context.Background(), s, src, start, end.Add(24*time.Hour))
	if err != nil || third.Observations != 0 || third.UsageEvents != 0 || openCodeCursor(t, s, src).Generation != complete.Generation || summary(t, s).Observations != 1 {
		t.Fatalf("unchanged replay rewrote evidence: %+v %v", third, err)
	}
	if actual, err := os.ReadFile(src.Path); err != nil || string(actual) != string(body) {
		t.Fatalf("source changed: %v", err)
	}
}

func TestOpenCodeFileWindowPreservesEarlierUnboundedEvidence(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, "private")
	s, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Join(private, "config"), DBPath: filepath.Join(private, "activity.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	src := ai.LocalActivitySource{Harness: "opencode", Type: "json", Path: filepath.Join(root, "msg_old.json")}
	if err := os.WriteFile(src.Path, []byte(`{"id":"msg_old","sessionID":"ses_fixture","role":"assistant","time":{"created":1795600000000},"tokens":{"input":3}}`), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := CollectOpenCodeFile(context.Background(), s, src)
	if err != nil || first.Observations != 1 || first.UsageEvents != 1 {
		t.Fatalf("unbounded evidence: %+v %v", first, err)
	}
	initial := openCodeCursor(t, s, src)
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	end := start.Add(7 * 24 * time.Hour)
	windowed, err := CollectOpenCodeFileDateRange(context.Background(), s, src, start, end)
	if err != nil || windowed.Observations != 0 || windowed.UsageEvents != 0 || summary(t, s).Observations != 1 || summary(t, s).UsageEvents != 1 {
		t.Fatalf("window removed prior history: %+v %v", windowed, err)
	}
	current := openCodeCursor(t, s, src)
	if current.Generation != initial.Generation || current.Fingerprint != initial.Fingerprint || current.SourceIdentity != initial.SourceIdentity {
		t.Fatalf("prior evidence checkpoint changed: %+v", current)
	}
	replay, err := CollectOpenCodeFile(context.Background(), s, src)
	if err != nil || replay.Observations != 0 || summary(t, s).Observations != 1 || openCodeCursor(t, s, src).Generation != initial.Generation {
		t.Fatalf("unchanged unbounded replay: %+v %v", replay, err)
	}
}

func TestOpenCodeFileFirstWindowSkipsOldWithoutPermanentDeferral(t *testing.T) {
	root := t.TempDir()
	s, err := activitystore.Open(context.Background(), activitystore.Options{
		ConfigDir: filepath.Join(root, "private", "config"), DBPath: filepath.Join(root, "private", "activity.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	source := ai.LocalActivitySource{Harness: "opencode", Type: "json", Path: filepath.Join(root, "msg_old.json")}
	if err := os.WriteFile(source.Path, []byte(`{"id":"msg_old","sessionID":"ses_synthetic","role":"user","time":{"created":1790000000000}}`), 0600); err != nil {
		t.Fatal(err)
	}
	start, end := time.UnixMilli(1795500000000).UTC(), time.UnixMilli(1795700000000).UTC()
	out, err := CollectOpenCodeFileDateRange(context.Background(), s, source, start, end)
	if err != nil || out.Status != "complete" || summary(t, s).Observations != 0 {
		t.Fatalf("old-only first import should complete empty: %+v %v", out, err)
	}
}

func TestOpenCodeFileRepairsEarlierCompleteEmptyCutoff(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, "private")
	s, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Join(private, "config"), DBPath: filepath.Join(private, "activity.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	src := ai.LocalActivitySource{Harness: "opencode", Type: "json", Path: filepath.Join(root, "msg_future.json")}
	if err := os.WriteFile(src.Path, []byte(`{"id":"msg_future","sessionID":"ses_fixture","role":"assistant","time":{"created":1796950800000},"tokens":{"input":3}}`), 0600); err != nil {
		t.Fatal(err)
	}
	read, err := ai.ReadLocalOpenCodeFile(context.Background(), src, ai.ClockoliJSONLCursor{})
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.SourceID(src.Harness, src.Type, src.Path)
	if err != nil {
		t.Fatal(err)
	}
	prior := activitystore.CursorState{Generation: 1, Offset: read.Cursor.Offset, SourceSize: read.Cursor.SourceSize, Fingerprint: s.ScopedID("opencode-file-content", read.Cursor.PrefixSHA256), SourceIdentity: s.ScopedID("opencode-file-identity", read.Cursor.SourceID), Status: "complete"}
	if err := s.Apply(context.Background(), activitystore.Batch{Source: activitystore.Source{ID: id, Harness: src.Harness, Type: src.Type, CursorState: prior}, Outcome: activitystore.ScanOutcome{Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	end := start.Add(8 * 24 * time.Hour)
	out, err := CollectOpenCodeFileDateRange(context.Background(), s, src, start, end)
	if err != nil || out.Observations != 1 || out.UsageEvents != 1 || summary(t, s).Observations != 1 || openCodeCursor(t, s, src).Generation != prior.Generation+1 {
		t.Fatalf("complete empty cursor hid now-eligible evidence: %+v %v", out, err)
	}
}
