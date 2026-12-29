//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestAttributionV10PrivateMigrationKeepsDecisionsAndErasesText(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	private := "Mélanie PrivateMigrationName42"
	contextID, taskID := s.ScopedID("context", "migrated"), s.ScopedID("task", "migrated")
	for _, q := range []string{
		`DROP TRIGGER attribution_source_changed`,
		`DROP TABLE attribution_overrides`,
		`CREATE TABLE attribution_overrides(context_id TEXT PRIMARY KEY,choice_id TEXT NOT NULL)`,
		`PRAGMA user_version=10`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO attribution_overrides(context_id,choice_id) VALUES(?,?)`, contextID, taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO attribution_usage(id,context_id,model_id,prompt_version,input_tokens,output_tokens) VALUES(?,?,'model','v1',3,4)`, s.ScopedID("invocation", "migrated"), contextID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO attribution_tasks(id,revision,text) VALUES(?,1,?)`, taskID, private); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO attribution_task_fts(rowid,text) SELECT rowid,text FROM attribution_tasks WHERE id=?`, taskID); err != nil {
		t.Fatal(err)
	}
	activityID := s.ScopedID("activity", "migrated")
	if _, err := s.db.Exec(`INSERT INTO attribution_activities(id,source_id,generation,fingerprint,offset,status,source_size,source_identity,text) VALUES(?,?,?,?,?,?,?,?,?)`, activityID, id, 1, strings.Repeat("a", 64), 42, "complete", 42, "", private); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO attribution_activity_fts(rowid,text) SELECT rowid,text FROM attribution_activities WHERE id=?`, activityID); err != nil {
		t.Fatal(err)
	}
	uri := sqliteFileURI(opts.DBPath)
	reader, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	readTx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	var version int
	if err := readTx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 10 {
		t.Fatalf("v10 reader: %d %v", version, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := Open(ctx, opts); err == nil || !strings.Contains(err.Error(), "checkpoint") {
		if got != nil {
			_ = got.Close()
		}
		t.Fatalf("migration accepted busy checkpoint: %v", err)
	}
	if err := readTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		if got != nil {
			_ = got.Close()
		}
		t.Fatalf("migration pending flag lost: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got, err := reopened.SearchAttributionTasks(ctx, "Mélanie", 10); err != nil || len(got) != 1 {
		t.Fatalf("migration task index: %v %v", got, err)
	}
	if got, err := reopened.SearchActivities(ctx, "PrivateMigrationName42", 10); err != nil || len(got) != 1 {
		t.Fatalf("migration activity index: %v %v", got, err)
	}
	var choice string
	if err := reopened.db.QueryRow(`SELECT choice_id FROM attribution_overrides WHERE context_id=? AND candidate_id=?`, contextID, taskID).Scan(&choice); err != nil || choice != taskID {
		t.Fatalf("manual migration: %v", err)
	}
	if usage, err := reopened.AttributionUsageTotal(ctx); err != nil || usage != 7 {
		t.Fatalf("usage migration: %d %v", usage, err)
	}
	for _, path := range []string{opts.DBPath, opts.DBPath + "-wal"} {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(private)) || bytes.Contains(data, []byte("PrivateMigrationName42")) {
			t.Fatalf("plaintext retained in %s", path)
		}
	}
}

func TestAttributionPendingCompactionSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	s, opts, _ := fixture(t)
	private := "SyntheticPendingPlaintext42"
	if _, err := s.db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA secure_delete=OFF`); err != nil {
		t.Fatal(err)
	}
	// A committed v11 rewrite can leave old bytes in unallocated pages.
	if _, err := s.db.Exec(`CREATE TABLE synthetic_old_private(text TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO synthetic_old_private VALUES(?)`, private); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TABLE synthetic_old_private`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO attribution_compaction_pending(id) VALUES(1)`); err != nil {
		t.Fatal(err)
	}
	uri := sqliteFileURI(opts.DBPath)
	reader, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	readTx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	var version int
	if err := readTx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, open := range []func(context.Context, Options) (*Store, error){OpenExisting, OpenExistingWritable} {
		if got, err := open(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
			if got != nil {
				_ = got.Close()
			}
			t.Fatalf("pending storage accepted: %v", err)
		}
	}
	seenPrivate := false
	for _, path := range []string{opts.DBPath, opts.DBPath + "-wal"} {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		seenPrivate = seenPrivate || bytes.Contains(data, []byte(private))
	}
	if !seenPrivate {
		t.Fatal("synthetic fixture has no physical plaintext to erase")
	}
	if got, err := Open(ctx, opts); err == nil || !strings.Contains(err.Error(), "checkpoint") {
		if got != nil {
			_ = got.Close()
		}
		t.Fatalf("busy checkpoint accepted: %v", err)
	}
	if err := readTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		if got != nil {
			_ = got.Close()
		}
		t.Fatalf("pending marker lost after failed checkpoint: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{opts.DBPath, opts.DBPath + "-wal"} {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(private)) {
			t.Fatalf("private bytes retained in %s", path)
		}
	}
	if ready, err := OpenExisting(ctx, opts); err != nil {
		t.Fatal(err)
	} else {
		_ = ready.Close()
	}
}

func TestAttributionV11WithoutMarkerRequiresCompaction(t *testing.T) {
	ctx := context.Background()
	s, opts, _ := fixture(t)
	private := "LegacyV11UncompactedName42"
	if _, err := s.db.Exec(`PRAGMA secure_delete=OFF`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`CREATE TABLE legacy_private(text TEXT)`, `INSERT INTO legacy_private VALUES('LegacyV11UncompactedName42')`, `DROP TABLE legacy_private`, `DROP TABLE attribution_compaction_pending`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		if got != nil {
			_ = got.Close()
		}
		t.Fatalf("unmarked v11 accepted: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{opts.DBPath, opts.DBPath + "-wal"} {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(private)) {
			t.Fatalf("legacy plaintext retained in %s", path)
		}
	}
	if ready, err := OpenExisting(ctx, opts); err != nil {
		t.Fatal(err)
	} else {
		_ = ready.Close()
	}
}

func TestAttributionTextNeverStoredRaw(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, id)
	secret := "Mélanie PrivateName42 apiKeySecret"
	a := IndexedActivity{ID: s.ScopedID("activity", "private"), Text: secret}
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{a}); err != nil {
		t.Fatal(err)
	}
	task := AttributionTask{ID: s.ScopedID("task", "private"), Text: secret}
	if _, err := s.UpsertAttributionTask(ctx, task, 0); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"attribution_activities", "attribution_activity_fts", "attribution_tasks", "attribution_task_fts"} {
		var text string
		if err := s.db.QueryRow("SELECT text FROM " + table + " LIMIT 1").Scan(&text); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, "PrivateName42") || strings.Contains(text, "Mélanie") || strings.Contains(text, "apiKeySecret") {
			t.Fatalf("raw content in %s", table)
		}
	}
	if got, err := s.SearchActivities(ctx, "Mélanie", 10); err != nil || len(got) != 1 {
		t.Fatalf("unicode activity lookup: %v %v", got, err)
	}
	if got, err := s.SearchAttributionTasks(ctx, "PrivateName42", 10); err != nil || len(got) != 1 {
		t.Fatalf("task lookup: %v %v", got, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{opts.DBPath, opts.DBPath + "-wal"} {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"Mélanie", "PrivateName42", "apiKeySecret"} {
			if bytes.Contains(data, []byte(word)) {
				t.Fatalf("raw lexical text in %s", path)
			}
		}
	}
}

func TestAttributionDerivedRowsRemovedOnPublication(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, id)
	if err := s.ReplaceIndexedActivities(ctx, id, cursor, []IndexedActivity{{ID: s.ScopedID("activity", "old"), Text: "private archival"}}); err != nil {
		t.Fatal(err)
	}
	next := batch(id)
	next.Expected = &cursor
	next.Replace = true
	next.Source.Generation++
	if err := s.Apply(ctx, next); err != nil {
		t.Fatal(err)
	}
	var count int
	for _, table := range []string{"attribution_activities", "attribution_activity_fts"} {
		if err := s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s retained %d: %v", table, count, err)
		}
	}
}

func TestAttributionRejectsPartialAndUnrelatedSegments(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	cursor, _, _ := s.Cursor(ctx, id)
	task := s.ScopedID("task", "segment-check")
	if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: task, Text: "task"}, 0); err != nil {
		t.Fatal(err)
	}
	seg := AttributionSegment{ID: s.ScopedID("segment", "unrelated"), SourceID: id, StartMS: 90000, EndMS: 91000, TaskID: task, TaskRevision: 1}
	if err := s.ReplaceAttributionSegments(ctx, id, cursor, []AttributionSegment{seg}); err == nil {
		t.Fatal("unrelated segment accepted")
	}
	cursor.Status = "partial"
	if err := s.ReplaceAttributionSegments(ctx, id, cursor, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("partial cursor accepted: %v", err)
	}
}

func TestAttributionOverrideDoesNotLeakCandidates(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	a, b := s.ScopedID("task", "override-a"), s.ScopedID("task", "override-b")
	for _, id := range []string{a, b} {
		if _, err := s.UpsertAttributionTask(ctx, AttributionTask{ID: id, Text: "task"}, 0); err != nil {
			t.Fatal(err)
		}
	}
	contextID := s.ScopedID("context", "shared")
	if err := s.SetAttributionOverride(ctx, contextID, a); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAttributionCandidateOverride(ctx, contextID, b, a); err != nil {
		t.Fatal(err)
	}
	key := AttributionPrediction{ContextID: contextID, CandidateID: b, ModelID: "model", PromptVersion: "v1", TaskRevision: 1}
	if got, ok, err := s.AttributionDecision(ctx, key); err != nil || !ok || !got.Manual || got.ChoiceID != a {
		t.Fatalf("explicit rejection lost: %+v %v %v", got, ok, err)
	}
	if err := s.ClearAttributionCandidateOverride(ctx, contextID, b); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.AttributionDecision(ctx, key); err != nil || ok {
		t.Fatalf("override leaked: %+v %v %v", got, ok, err)
	}
	key.CandidateID = a
	if got, ok, err := s.AttributionDecision(ctx, key); err != nil || !ok || !got.Manual || got.ChoiceID != a {
		t.Fatalf("manual decision: %+v %v %v", got, ok, err)
	}
}
