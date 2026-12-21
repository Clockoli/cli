package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestImportChatsOneCommandDryRunMatchReplayAndCalendar(t *testing.T) {
	for _, tc := range []struct{ format, file string }{
		{"chatgpt", "chatgpt"},
		{"claude", "claude-conversations.json"},
		{"gemini", "MyActivity.json"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			bridge := filepath.Join(root, "bridge")
			if err = os.Mkdir(bridge, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CLOCKOLI_BRIDGE_DIR", bridge)
			db := filepath.Join(root, "activity.sqlite")
			path := filepath.Join("..", "chatexport", "testdata", tc.file)
			if tc.format == "chatgpt" {
				path = filepath.Join(root, "conversations.json")
				data := `[{"id":"demo","title":"Release notes","current_node":"u","mapping":{"u":{"id":"u","parent":null,"children":[],"message":{"id":"m","author":{"role":"user"},"create_time":1787745600,"content":{"parts":["Prepare the release notes"]}}}}}]`
				if err = os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			at := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
			record := clockolitime.Record{ID: "01K3X7Q8N8F4J7R2JQZ5AKP1MD", ActorKind: "human", ActorID: "github:123", TaskKind: "manual", TaskID: "release", URL: "https://example.test/tasks/release", Title: "Release notes", StartUTC: at.Add(-time.Hour), EndUTC: at.Add(time.Hour), KnownMS: at.Add(-time.Hour).UnixMilli()}
			transport := clockolitime.TransportSnapshot{Directory: filepath.Join(bridge, strings.Repeat("b", 32)), Snapshot: clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: []clockolitime.Record{record}}, Repository: clockolitime.RepositoryScope{ID: 42, Branch: "clockoli/users/alice", StorageLogin: "alice", HeadSHA: strings.Repeat("a", 40)}, Actors: []clockolitime.TransportActor{{Kind: "human", ID: "github:123", Name: "alice"}}}
			runner := &allChatsRunner{}
			deps := chatWorkflowDependencies{
				snapshot: func() (clockolitime.TransportSnapshot, error) { return transport, nil },
				model:    func() (string, error) { return "synthetic-model", nil },
				runner:   func() (string, ap.StructuredRunner, error) { return "synthetic-model", runner, nil },
				publish:  publishChatCalendar,
			}
			args := []string{"--source", path, "--account", "personal", "--db", db, "--from", "2026-08-26", "--to", "2026-08-27", "--provider", "codex", "--ack-codex-read-only-risk"}
			run := func(extra ...string) chatWorkflowResult {
				t.Helper()
				var out, diag bytes.Buffer
				code := runImportChatsWith(append(append([]string(nil), args...), extra...), &out, &diag, deps)
				if code != 0 {
					t.Fatalf("workflow: code=%d out=%s diag=%s", code, out.String(), diag.String())
				}
				var report chatWorkflowResult
				if err := json.Unmarshal(out.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
				return report
			}
			dry := run("--dry-run")
			if dry.State != "dry-run" || dry.Plan == nil || dry.Plan.Eligible == 0 || dry.Plan.PlannedBatches == 0 || runner.inner.calls != 0 {
				t.Fatalf("dry plan: %+v calls=%d", dry, runner.inner.calls)
			}
			if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("dry run wrote database: %v", err)
			}
			if _, err := os.Stat(filepath.Join(bridge, clockolitime.CalendarFile)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("dry run wrote calendar: %v", err)
			}
			deps.publish = func(*activitystore.Store, clockolitime.TransportSnapshot) (int, bool, error) {
				return 0, false, errors.New("temporary calendar failure")
			}
			var interruptedOut, interruptedDiag bytes.Buffer
			if code := runImportChatsWith(args, &interruptedOut, &interruptedDiag, deps); code == 0 || runner.inner.calls != 1 {
				t.Fatalf("interrupted publication: code=%d calls=%d out=%s diag=%s", code, runner.inner.calls, interruptedOut.String(), interruptedDiag.String())
			}
			var interrupted chatWorkflowResult
			if err := json.Unmarshal(interruptedOut.Bytes(), &interrupted); err != nil || interrupted.State != "partial" || interrupted.Summary == nil || interrupted.Summary.Calls != 1 || interrupted.Summary.Published == 0 {
				t.Fatalf("decision not saved before calendar failure: %+v %v", interrupted, err)
			}
			deps.publish = publishChatCalendar
			first := run()
			if first.State != "complete" || first.Summary == nil || first.Summary.Calls != 0 || len(first.Links) == 0 || first.Calendar == "" || runner.inner.calls != 1 {
				t.Fatalf("recovery: %+v calls=%d", first, runner.inner.calls)
			}
			for _, link := range first.Links {
				if link.ExecutionMS != nil || link.NativeTokens != nil {
					t.Fatal("fabricated resources")
				}
			}
			if _, err := os.Stat(filepath.Join(bridge, clockolitime.CalendarFile)); err != nil {
				t.Fatalf("calendar not published: %v", err)
			}
			var calendar taskCalendar
			data, err := os.ReadFile(filepath.Join(bridge, clockolitime.CalendarFile))
			if err != nil || json.Unmarshal(data, &calendar) != nil || calendar.Generated <= 0 {
				t.Fatalf("invalid published calendar: %v", err)
			}
			steady := run()
			if steady.Summary == nil || steady.Summary.Calls != 0 || runner.inner.calls != 1 || len(steady.Links) != len(first.Links) {
				t.Fatalf("replay: %+v calls=%d", steady, runner.inner.calls)
			}
			preview := run("--dry-run")
			if preview.Plan == nil || preview.Plan.PlannedBatches != 0 || preview.Plan.Reused == 0 || runner.inner.calls != 1 {
				t.Fatalf("unchanged preview: %+v calls=%d", preview, runner.inner.calls)
			}
			store, err := activitystore.OpenExistingWritable(context.Background(), attributionOptions(db))
			if err != nil {
				t.Fatal(err)
			}
			summary, err := store.Summary(context.Background())
			store.Close()
			if err != nil || summary.UsageEvents != 0 {
				t.Fatalf("invented usage: %+v %v", summary, err)
			}
		})
	}
}
