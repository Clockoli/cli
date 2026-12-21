//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
)

const syntheticWork = `{"schema_version":1,"record_type":"work","id":"01K3X7Q8N8F4J7R2JQZ5AKP1MD","actor":{"kind":"human","id":"github:42","name":"alice"},"producer":{"kind":"browser_extension","name":"clockoli-chrome","version":"1.0"},"work_item":{"kind":"github_issue","id":"url:https://github.com/acme/foo/issues/123","url":"https://github.com/acme/foo/issues/123","title":"Fix"},"description":"","activity":{"state":"completed","started_at":"2026-08-26T08:15:00.123Z","ended_at":"2026-08-26T09:42:00.456Z","local_date":"2026-08-26","timezone":"Europe/Berlin"},"metadata":{},"metrics":{},"created_at":"2026-08-26T08:15:00.123Z","updated_at":"2026-08-26T09:42:00.456Z"}`

func TestCLIClockoliTimeImportLifecycle(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "export")
	if err := os.MkdirAll(filepath.Join(dir, ".clockoli"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".clockoli", "user.json"), []byte(`{"version":1,"githubUserId":42,"storageLogin":"alice"}`), 0600); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(dir, ".clockoli", "tasks.json")
	if err := os.WriteFile(index, []byte(`{"version":1,"storageLogin":"alice","tasks":{"https://github.com/acme/foo/issues/123":{"totalSeconds":5220,"sessionCount":1,"recordIds":["01K3X7Q8N8F4J7R2JQZ5AKP1MD"]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	monthly := filepath.Join(dir, "times", "2026-08")
	if err := os.MkdirAll(monthly, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(monthly, "alice.jsonl")
	if err := os.WriteFile(file, []byte(syntheticWork+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(root, "private", "activity.db")
	invoke := func(args ...string) map[string]any {
		t.Helper()
		var out, err bytes.Buffer
		if code := Run(args, &out, &err); code != 0 {
			t.Fatalf("import failed: exit=%d stderr=%q", code, err.String())
		}
		var result map[string]any
		if e := json.Unmarshal(out.Bytes(), &result); e != nil {
			t.Fatal(e)
		}
		return result
	}
	partial := []string{"import", "--source", file, "--destination", "github:123", "--db", db}
	first := invoke(partial...)
	if first["state"] != "partial" || first["import"].(map[string]any)["added"] != float64(1) {
		t.Fatalf("initial partial import: %+v", first)
	}
	replay := invoke(partial...)
	if replay["import"].(map[string]any)["revision"] != float64(1) || replay["import"].(map[string]any)["added"] != float64(0) {
		t.Fatalf("replay not idempotent: %+v", replay)
	}
	ctx := context.Background()
	store, err := activitystore.OpenExistingWritable(ctx, activitystore.Options{DBPath: db, ConfigDir: filepath.Dir(db)})
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.SourceID("hermes", "jsonl", filepath.Join(root, "synthetic-source"))
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := time.Parse(time.RFC3339, "2026-08-26T08:20:00Z")
	if err != nil {
		t.Fatal(err)
	}
	when := stamp.UnixMilli()
	session := store.ScopedID("synthetic-session", "one")
	observation := store.ScopedID("synthetic-observation", "one")
	secondObservation := store.ScopedID("synthetic-observation", "two")
	if err := store.Apply(ctx, activitystore.Batch{
		Source:       activitystore.Source{ID: source, Harness: "hermes", Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Offset: 1, SourceSize: 1, Fingerprint: strings.Repeat("a", 64), Status: "complete"}},
		Sessions:     []activitystore.Session{{ID: session, StartedMS: &when}},
		Observations: []activitystore.Observation{{ID: observation, SessionID: session, Kind: "message", Role: "assistant", TimestampMS: when}, {ID: secondObservation, SessionID: session, Kind: "message", Role: "assistant", TimestampMS: when}},
		Outcome:      activitystore.ScanOutcome{Status: "complete"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	match := invoke("match", "--at", "2026-08-27T00:00:00Z", "--days", "1", "--db", db)
	if match["processed"].(float64) < 1 {
		t.Fatalf("matching skipped source-owned observation: %+v", match)
	}
	var candidatesOut, candidatesErr bytes.Buffer
	if code := Run([]string{"candidates", "--at", "2026-08-27T00:00:00Z", "--days", "1", "--limit", "1", "--db", db}, &candidatesOut, &candidatesErr); code != 0 {
		t.Fatalf("candidate listing: exit=%d stderr=%q", code, candidatesErr.String())
	}
	var page struct {
		Items       []map[string]any `json:"items"`
		HasMore     bool             `json:"has_more"`
		NextAfterMS int64            `json:"next_after_ms"`
		NextAfterID string           `json:"next_after_id"`
	}
	if err := json.Unmarshal(candidatesOut.Bytes(), &page); err != nil || len(page.Items) != 1 || !page.HasMore || page.NextAfterMS != when || page.NextAfterID != page.Items[0]["observation_id"] {
		t.Fatalf("candidate listing missing local handle: %+v %v", page, err)
	}
	var nextOut, nextErr bytes.Buffer
	if code := Run([]string{"candidates", "--at", "2026-08-27T00:00:00Z", "--days", "1", "--limit", "1", "--after-ms", strconv.FormatInt(page.NextAfterMS, 10), "--after-id", page.NextAfterID, "--db", db}, &nextOut, &nextErr); code != 0 {
		t.Fatalf("candidate continuation: exit=%d stderr=%q", code, nextErr.String())
	}
	var lastPage struct {
		Items   []map[string]any `json:"items"`
		HasMore bool             `json:"has_more"`
	}
	if err := json.Unmarshal(nextOut.Bytes(), &lastPage); err != nil || len(lastPage.Items) != 1 || lastPage.HasMore || lastPage.Items[0]["observation_id"] == page.NextAfterID {
		t.Fatalf("candidate continuation omitted shared timestamp: %+v %v", lastPage, err)
	}
	seen := map[string]bool{page.NextAfterID: true, lastPage.Items[0]["observation_id"].(string): true}
	if !seen[observation] || !seen[secondObservation] {
		t.Fatal("candidate pages omitted an observation")
	}
	explanation := invoke("explain", "--observation", observation, "--db", db)
	if explanation["status"] != "unmatched" || len(explanation["candidates"].([]any)) != 1 {
		t.Fatalf("temporal overlap was auto-confirmed or omitted: %+v", explanation)
	}
	task := explanation["candidates"].([]any)[0].(map[string]any)["task_id"].(string)
	invoke("decide", "--observation", observation, "--task", task, "--action", "confirm", "--db", db)
	report := invoke("report", "--at", "2026-08-27T00:00:00Z", "--days", "1", "--db", db)
	if report["per_issue_token_usage_available"] != false || report["harnesses"].([]any)[0].(map[string]any)["assigned"] != float64(1) {
		t.Fatalf("manual attribution or token caveat missing: %+v", report)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte(`{"version":1,"storageLogin":"alice","tasks":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	complete := invoke("import", "--source", dir, "--destination", "github:123", "--complete", "--db", db)
	if complete["state"] != "complete" || complete["import"].(map[string]any)["deleted"] != float64(1) {
		t.Fatalf("authoritative deletion: %+v", complete)
	}
}
