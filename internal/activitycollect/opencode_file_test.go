package activitycollect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
