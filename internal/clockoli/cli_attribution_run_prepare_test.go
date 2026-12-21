package clockoli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"github.com/Clockoli/cli/internal/privatefs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitycollect"
	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestRunPreparationRepeatedTaskContextBoundedAndRevisioned(t *testing.T) {
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(private, "activity.sqlite")
	store, err := activitystore.Open(context.Background(), attributionOptions(db))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	graph := filepath.Join(private, "graph.json")
	if err := os.WriteFile(graph, []byte(`{"nodes":[],"edges":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	c := AttributionRunPreparation{Graph: graph, Destination: "local:fixture", StorageLogin: "tester", ActorKind: "human", ActorID: "github:123"}
	record := clockolitime.Record{TaskKind: "github_issue", TaskID: "url:https://github.com/acme/foo/issues/123", Title: "Repeated task title", Description: strings.Repeat("a", 900) + " suffix-one"}
	snapshot := clockolitime.AttributionSnapshot{}
	for i := 0; i < 100; i++ {
		snapshot.Records = append(snapshot.Records, record)
	}
	if err := runPreparationTasks(context.Background(), store, c, snapshot); err != nil {
		t.Fatalf("repeated task rejected: %v", err)
	}
	scope := store.ScopedID("clockoli-time-scope", c.Destination, c.StorageLogin, c.ActorKind, c.ActorID)
	id := store.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
	for expected := int64(1); expected <= 2; expected++ {
		rev, found, err := store.AttributionTaskRevision(context.Background(), id)
		if err != nil || !found || rev != expected {
			t.Fatalf("task revision=%d expected=%d found=%v err=%v", rev, expected, found, err)
		}
		if expected == 1 {
			if err := runPreparationTasks(context.Background(), store, c, snapshot); err != nil {
				t.Fatal(err)
			}
			snapshot.Records[99].Description = strings.Repeat("a", 900) + " suffix-two"
			if err := runPreparationTasks(context.Background(), store, c, snapshot); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestPrepareAttributionRunSnapshotCollectionAndReuse(t *testing.T) {
	export := timeExport(t)
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, content string) string {
		t.Helper()
		p := filepath.Join(private, name)
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	journal := put("source.jsonl", `{"type":"session_meta","timestamp":"2026-11-20T00:00:00Z","payload":{"id":"synthetic","source":"cli","git":{"repository_url":"https://github.com/acme/foo.git","branch":"feature/widget"}}}`+"\n"+`{"type":"response_item","timestamp":"2026-11-20T00:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title in foo"}]}}`+"\n")
	sourceMapBytes, _ := json.Marshal(map[string]any{"C1": map[string]any{"agent": "codex", "source_path": journal}, "H1": map[string]any{"agent": "hermes", "native_session_id": "hermes-synthetic"}})
	sourceMap := put("map.json", string(sourceMapBytes))
	state := filepath.Join(private, "state.sqlite")
	db, err := sql.Open("sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`create table sessions(id text,started_at real,ended_at real,title text,cwd text,git_repo_root text,git_branch text,parent_session_id text,created_source text); create table messages(id integer,session_id text,timestamp real,content text,message_uid text,role text,display_kind text,_compressed_summary integer)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`insert into sessions(id,started_at,title) values('hermes-synthetic',1795132800,'Synthetic title'); insert into messages(id,session_id,timestamp,content,message_uid,role) values(1,'hermes-synthetic',1795132802,'Fix private task title','uid-one','user')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(private, "store")
	if err := os.Mkdir(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	config := AttributionRunPreparation{DB: filepath.Join(storeDir, "activity.sqlite"), Directory: export, StorageLogin: "tester", Destination: "local:fixture", ActorKind: "human", ActorID: "github:123", AttestUnfiltered: true, SourceMap: sourceMap, IdentityKey: put("identity.key", "synthetic-identity-key"), AliasKey: put("alias.key", "synthetic-alias-key"), HermesState: state, Graph: put("graph.json", `{"nodes":[],"edges":[]}`), Output: filepath.Join(private, "prepared")}
	config.CohortStartUTC = "2026-11-19T00:00:00Z"
	config.CutoffUTC = "2026-11-21T00:00:00Z"
	withoutHermes := config
	withoutHermes.HermesState = ""
	if _, err := PrepareAttributionRun(context.Background(), withoutHermes); err == nil || !strings.Contains(err.Error(), "selected Hermes state mismatch") {
		t.Fatalf("selected Hermes without state was not rejected before writes: %v", err)
	}
	if _, err := os.Lstat(withoutHermes.Output); !os.IsNotExist(err) {
		t.Fatalf("selected Hermes without state created output: %v", err)
	}
	prepared, err := PrepareAttributionRun(context.Background(), config)
	if err != nil || prepared.DB != config.DB || prepared.Reused || prepared.Records != 1 || prepared.Sources != 2 || prepared.Indexed != 1 {
		t.Fatalf("initial preparation: result=%+v err=%v", prepared, err)
	}
	readTaskRevision := func() int64 {
		t.Helper()
		store, err := activitystore.OpenExisting(context.Background(), attributionOptions(config.DB))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		snapshot, err := clockolitime.LoadDirectory(export, config.StorageLogin, clockolitime.Complete)
		if err != nil {
			t.Fatal(err)
		}
		if len(snapshot.Records) != 1 {
			t.Fatal("expected one synthetic record")
		}
		r := snapshot.Records[0]
		scopeID := store.ScopedID("clockoli-time-scope", config.Destination, config.StorageLogin, config.ActorKind, config.ActorID)
		id := store.ScopedID("clockoli-time-task", scopeID, r.TaskKind, r.TaskID)
		revision, found, err := store.AttributionTaskRevision(context.Background(), id)
		if err != nil || !found {
			t.Fatalf("task was not upserted in shared store: found=%v err=%v", found, err)
		}
		return revision
	}
	firstTaskRevision := readTaskRevision()
	for _, name := range []string{prepared.DB, prepared.Manifest, prepared.Wire, filepath.Join(prepared.Workspace, "complete.json")} {
		info, e := os.Stat(name)
		if e != nil || privatefs.Perm(name, info)&0077 != 0 {
			t.Fatalf("private artifact missing or exposed: %v", e)
		}
	}
	manifest, err := os.ReadFile(prepared.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), syntheticTimeURL) || !strings.Contains(string(manifest), runPreparationTaskAlias(syntheticTimeURL)) || !strings.Contains(string(manifest), "Private task title") || !strings.Contains(string(manifest), "2026-08-26T08:15:00.000Z") {
		t.Fatal("manifest is not derived from validated completed intervals")
	}
	second, err := PrepareAttributionRun(context.Background(), config)
	if err != nil || !second.Reused || second.Wire != prepared.Wire {
		t.Fatalf("unchanged reuse: %+v %v", second, err)
	}
	// A prior collector can have marked the selected sealed source missing.
	// Reuse must restore its exact cursor before native mapping reads the store.
	shared, err := activitystore.OpenExistingWritable(context.Background(), attributionOptions(config.DB))
	if err != nil {
		t.Fatal(err)
	}
	sealedID, err := shared.SourceID("hermes", "sqlite", state)
	if err != nil {
		t.Fatal(err)
	}
	prior, exists, err := shared.Cursor(context.Background(), sealedID)
	if err != nil || !exists || prior.Status != "complete" {
		t.Fatal("initial sealed cursor absent")
	}
	if _, err := activitycollect.ReconcileMissing(context.Background(), shared, "hermes", nil); err != nil {
		t.Fatal(err)
	}
	if err := shared.Close(); err != nil {
		t.Fatal(err)
	}
	if repaired, err := PrepareAttributionRun(context.Background(), config); err != nil || !repaired.Reused || repaired.Wire != prepared.Wire {
		t.Fatalf("reuse did not refresh sealed source: %+v %v", repaired, err)
	}
	shared, err = activitystore.OpenExisting(context.Background(), attributionOptions(config.DB))
	if err != nil {
		t.Fatal(err)
	}
	current, exists, err := shared.Cursor(context.Background(), sealedID)
	_ = shared.Close()
	if err != nil || !exists || current != prior {
		t.Fatalf("sealed replay cursor changed: prior=%+v current=%+v err=%v", prior, current, err)
	}
	// A validated provider result is a runtime artifact, not a change to the
	// immutable preparation. Restarts must be able to publish it from the same
	// workspace and store without re-inference.
	if err := os.WriteFile(filepath.Join(prepared.Port, "batch", "validated-results.json"), []byte(`{"synthetic":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if replay, err := PrepareAttributionRun(context.Background(), config); err != nil || !replay.Reused || replay.DB != config.DB {
		t.Fatalf("provider result broke preparation replay: %+v %v", replay, err)
	}
	cache := filepath.Join(private, "run-cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	runArgs := []string{"attribution", "run", "--db", config.DB, "--directory", config.Directory, "--source-map", config.SourceMap, "--identity-key", config.IdentityKey, "--alias-key", config.AliasKey, "--hermes-state", config.HermesState, "--graph", config.Graph, "--cache-root", cache, "--storage-login", config.StorageLogin, "--destination", config.Destination, "--actor-kind", config.ActorKind, "--actor-id", config.ActorID, "--cohort-start-utc", "2026-08-25T00:00:00.000Z", "--cutoff-utc", "2026-12-02T00:00:00.000Z", "--complete", "--attest-unfiltered", "--provider", "codex", "--codex-executable", filepath.Join(t.TempDir(), "never-execute"), "--codex-model", "synthetic-model", "--ack-codex-read-only-risk"}
	var stdout, stderr bytes.Buffer
	if code := Run(runArgs, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), `"state":"review_required"`) {
		t.Fatalf("normal run did not prepare for review: code=%d out=%q diag=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(runArgs, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), `"state":"review_required"`) {
		t.Fatalf("normal unchanged run was not reusable: code=%d out=%q diag=%q", code, stdout.String(), stderr.String())
	}
	// An interrupted, unsealed create-once workspace remains private evidence,
	// but it must not permanently block an unchanged normal run.
	retryCache := filepath.Join(private, "retry-cache")
	if err := os.Mkdir(retryCache, 0700); err != nil {
		t.Fatal(err)
	}
	retryArgs := append([]string(nil), runArgs...)
	for i := range retryArgs {
		if retryArgs[i] == "--cache-root" {
			retryArgs[i+1] = retryCache
			break
		}
	}
	runRetry := func() {
		t.Helper()
		stdout.Reset()
		stderr.Reset()
		if code := Run(retryArgs, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), `"state":"review_required"`) {
			t.Fatalf("interrupted preparation retry: code=%d out=%q diag=%q", code, stdout.String(), stderr.String())
		}
	}
	// The managed cache lock is permanent metadata, not a prepared workspace.
	readWorkspaces := func(path string) ([]os.DirEntry, error) {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		workspaces := entries[:0]
		for _, entry := range entries {
			if entry.Name() != ".cache.lock" {
				workspaces = append(workspaces, entry)
			}
		}
		return workspaces, nil
	}
	runRetry()
	entries, err := readWorkspaces(retryCache)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one initial preparation: count=%d err=%v", len(entries), err)
	}
	firstWorkspace := filepath.Join(retryCache, entries[0].Name())
	if err := os.Remove(filepath.Join(firstWorkspace, "complete.json")); err != nil {
		t.Fatal(err)
	}
	runRetry()
	if _, err := os.Stat(filepath.Join(firstWorkspace, "complete.json")); !os.IsNotExist(err) {
		t.Fatal("interrupted workspace was overwritten")
	}
	entries, err = readWorkspaces(retryCache)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected a new retry workspace: count=%d err=%v", len(entries), err)
	}
	runRetry()
	if entries, err = readWorkspaces(retryCache); err != nil || len(entries) != 2 {
		t.Fatalf("unchanged retry was not reused: count=%d err=%v", len(entries), err)
	}
	// Once inference might have started, losing the preparation seal cannot
	// permit a fresh suffix and an automatic second provider invocation.
	secondWorkspace := filepath.Join(retryCache, entries[1].Name())
	if err := os.WriteFile(filepath.Join(secondWorkspace, "port", "batch", ".validated-results.incomplete"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(secondWorkspace, "complete.json")); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(retryArgs, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), `"state":"partial"`) || !strings.Contains(stdout.String(), `"provider_calls":0`) {
		t.Fatalf("inference marker bypassed: code=%d out=%q diag=%q", code, stdout.String(), stderr.String())
	}
	if entries, err = readWorkspaces(retryCache); err != nil || len(entries) != 2 {
		t.Fatalf("inference marker created another workspace: count=%d err=%v", len(entries), err)
	}
	// Incremental planning can write only a subset wire and return for
	// review before any provider call. That directory alone is not a bill.
	externalCache := filepath.Join(private, "external-retry-cache")
	if err := os.Mkdir(externalCache, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range retryArgs {
		if retryArgs[i] == "--cache-root" {
			retryArgs[i+1] = externalCache
			break
		}
	}
	runRetry()
	externalEntries, err := readWorkspaces(externalCache)
	if err != nil || len(externalEntries) != 1 {
		t.Fatalf("expected one initial external preparation: count=%d err=%v", len(externalEntries), err)
	}
	externalWorkspace := filepath.Join(externalCache, externalEntries[0].Name())
	subsetBatch := filepath.Join(externalCache, ".incremental-batches-v1", externalEntries[0].Name(), "batch")
	if err := os.MkdirAll(subsetBatch, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subsetBatch, "provider-wire-stdin.txt"), []byte("pre-inference subset"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(externalWorkspace, "complete.json")); err != nil {
		t.Fatal(err)
	}
	runRetry()
	if _, err := os.Stat(filepath.Join(externalWorkspace, "complete.json")); !os.IsNotExist(err) {
		t.Fatal("unsealed incremental workspace was overwritten")
	}
	if sealed, err := filepath.Glob(filepath.Join(externalCache, "*", "complete.json")); err != nil || len(sealed) != 1 {
		t.Fatalf("pre-inference incremental retry not sealed: count=%d err=%v", len(sealed), err)
	}
	if err := os.WriteFile(filepath.Join(subsetBatch, ".validated-results.incomplete"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(retryArgs, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), `"state":"partial"`) || !strings.Contains(stdout.String(), `"provider_calls":0`) {
		t.Fatalf("incremental inference marker bypassed: code=%d out=%q diag=%q", code, stdout.String(), stderr.String())
	}
	if sealed, err := filepath.Glob(filepath.Join(externalCache, "*", "complete.json")); err != nil || len(sealed) != 1 {
		t.Fatalf("incremental inference marker created another workspace: count=%d err=%v", len(sealed), err)
	}
	// Exercise the same normal entry point with a locally supplied, exact-case
	// response. This must publish without launching Codex or changing the
	// successful frozen model result.
	var offer struct {
		Cases []struct {
			ID      string   `json:"case_id"`
			Options []string `json:"task_options"`
		} `json:"cases"`
	}
	draft, err := os.ReadFile(filepath.Join(prepared.Port, "batch", "provider-input-draft-v4.json"))
	if err != nil || json.Unmarshal(draft, &offer) != nil || len(offer.Cases) != 1 || len(offer.Cases[0].Options) != 1 {
		t.Fatalf("expected one synthetic case and one offer: %v", err)
	}
	testResponse, _ := json.Marshal(map[string]any{"results": []any{map[string]any{"case_id": offer.Cases[0].ID, "selected_task_ids": offer.Cases[0].Options, "confidence": "high", "reason_code": "contextual_work"}}})
	fixture := put("test-response.json", string(testResponse))
	testArgs := append([]string(nil), runArgs[:len(runArgs)-7]...)
	testArgs = append(testArgs, "--provider", "test", "--test-response", fixture)
	blocked, err := sql.Open("sqlite", config.DB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blocked.Exec(`create trigger reject_test_publication before insert on reconciliation_decisions begin select raise(abort,'synthetic publication failure'); end`); err != nil {
		t.Fatal(err)
	}
	if err := blocked.Close(); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(testArgs, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), `"state":"partial"`) {
		t.Fatalf("injected publication failure was not partial: code=%d out=%q diag=%q", code, stdout.String(), stderr.String())
	}
	blocked, err = sql.Open("sqlite", config.DB)
	if err != nil {
		t.Fatal(err)
	}
	var priorUsage, priorDecisions int
	if err := blocked.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-test'`).Scan(&priorUsage); err != nil {
		t.Fatal(err)
	}
	if err := blocked.QueryRow(`select count(*) from reconciliation_decisions`).Scan(&priorDecisions); err != nil {
		t.Fatal(err)
	}
	if priorUsage != 1 || priorDecisions != 0 {
		t.Fatalf("selection not durable before failed publication: usage=%d decisions=%d", priorUsage, priorDecisions)
	}
	if _, err := blocked.Exec(`drop trigger reject_test_publication`); err != nil {
		t.Fatal(err)
	}
	if err := blocked.Close(); err != nil {
		t.Fatal(err)
	}
	results, err := filepath.Glob(filepath.Join(cache, "*", "port", "batch", "validated-results.json"))
	if err != nil || len(results) != 0 {
		t.Fatal("synthetic provider unexpectedly persisted a response file")
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(testArgs, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), `"state":"complete"`) || !strings.Contains(stdout.String(), `"provider_calls":0`) {
		t.Fatalf("normal synthetic publication failed: code=%d out=%q diag=%q", code, stdout.String(), stderr.String())
	}
	results, err = filepath.Glob(filepath.Join(cache, "*", "port", "batch", "validated-results.json"))
	if err != nil || len(results) != 0 {
		t.Fatal("response was created instead of recovering persisted choices")
	}
	readPublished := func() (int, int) {
		t.Helper()
		s, err := activitystore.OpenExisting(context.Background(), attributionOptions(config.DB))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		sid := s.ScopedID("clockoli-time-scope", config.Destination, config.StorageLogin, config.ActorKind, config.ActorID)
		rows, more, err := s.ListReconciliationDecisions(context.Background(), sid, 100)
		if err != nil || more {
			t.Fatalf("read published decisions: %v", err)
		}
		count := 0
		for _, row := range rows {
			if row.Outcome == "linked" {
				count++
			}
		}
		read, err := sql.Open("sqlite", config.DB)
		if err != nil {
			t.Fatal(err)
		}
		defer read.Close()
		var usage int
		if err := read.QueryRow(`select count(*) from attribution_usage where model_id='synthetic-test'`).Scan(&usage); err != nil {
			t.Fatal(err)
		}
		return count, usage
	}
	if links, usage := readPublished(); links != 1 || usage != 1 {
		t.Fatalf("not one linked pair and one batch usage: links=%d usage=%d", links, usage)
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(testArgs, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), `"provider_calls":0`) {
		t.Fatalf("normal restart replay failed: code=%d out=%q diag=%q", code, stdout.String(), stderr.String())
	}
	if links, usage := readPublished(); links != 1 || usage != 1 {
		t.Fatalf("restart duplicated rows: links=%d usage=%d", links, usage)
	}
	// Changed source invalidates the create-once workspace rather than retaining
	// an old batch or replacing a previously prepared provider-visible wire.
	file, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteString(`{"type":"event_msg","timestamp":"2026-11-20T00:00:04Z","payload":{"type":"task_complete","turn_id":"turn"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = PrepareAttributionRun(context.Background(), config); err == nil || !strings.Contains(err.Error(), "changed inputs") {
		t.Fatalf("changed source reused: %v", err)
	}
	config.Output = filepath.Join(private, "changed-source")
	if next, err := PrepareAttributionRun(context.Background(), config); err != nil || next.Reused || next.DB != prepared.DB {
		t.Fatalf("changed source new workspace: %+v %v", next, err)
	}
	if got := readTaskRevision(); got != firstTaskRevision {
		t.Fatalf("source-only change revised unchanged task: %d → %d", firstTaskRevision, got)
	}
	// The time snapshot is an independent cache dependency (not merely its
	// task-index totals). A new workspace must be chosen on a changed export.
	month := filepath.Join(export, "times", "2026-08", "tester.jsonl")
	data, err := os.ReadFile(month)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "PRIVATE-CANARY", "ANOTHER-CANARY", 1))
	if err = os.WriteFile(month, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = PrepareAttributionRun(context.Background(), config); err == nil || !strings.Contains(err.Error(), "changed inputs") {
		t.Fatalf("changed snapshot reused: %v", err)
	}
	config.Output = filepath.Join(private, "changed-snapshot")
	if next, err := PrepareAttributionRun(context.Background(), config); err != nil || next.Reused {
		t.Fatalf("changed snapshot new workspace: %+v %v", next, err)
	}
	if got := readTaskRevision(); got <= firstTaskRevision {
		t.Fatalf("changed task metadata did not revise stored task: %d → %d", firstTaskRevision, got)
	}
	config.Output = filepath.Join(private, "unattested")
	config.AttestUnfiltered = false
	if _, err := PrepareAttributionRun(context.Background(), config); err == nil {
		t.Fatal("unattested complete snapshot accepted")
	}
	if _, err := os.Stat(config.Output); !os.IsNotExist(err) {
		t.Fatal("unattested input created a workspace")
	}
	config.AttestUnfiltered = true
	config.Output = filepath.Join(private, "incomplete-source")
	if err := os.WriteFile(journal, []byte(`{"type":"session_meta","timestamp":"2026-11-20T00:00:00Z","payload":{"id":"synthetic","source":"cli"}}`+"\n"+`{"type":"response_item","timestamp":"2026-11-20T00:00:02Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix private task title"}]}}`+"\n"+`{"type":"response_item"`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareAttributionRun(context.Background(), config); err == nil || !strings.Contains(err.Error(), "collection incomplete") {
		t.Fatalf("incomplete source promoted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(config.Output, "complete.json")); !os.IsNotExist(err) {
		t.Fatal("incomplete source sealed a reusable workspace")
	}
	if _, err := os.Stat(filepath.Join(config.Output, "port")); !os.IsNotExist(err) {
		t.Fatal("incomplete source reached Python port")
	}
}
