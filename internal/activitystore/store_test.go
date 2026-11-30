//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

func fixture(t *testing.T) (*Store, Options, string) {
	t.Helper()
	dir := t.TempDir()
	o := Options{ConfigDir: filepath.Join(dir, "config"), DBPath: filepath.Join(dir, "data", "activity.sqlite")}
	s, e := Open(context.Background(), o)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	id, e := s.SourceID("hermes", "jsonl", filepath.Join(dir, "synthetic-session.jsonl"))
	if e != nil {
		t.Fatal(e)
	}
	return s, o, id
}
func batch(id string) Batch {
	return Batch{Source: Source{ID: id, Harness: "hermes", Type: "jsonl", Generation: 1, Offset: 42, SourceSize: 42, Fingerprint: strings.Repeat("a", 64), Status: "complete"}, Sessions: []Session{{ID: strings.Repeat("b", 64), StartedMS: ptr(100)}}, Turns: []Turn{{ID: strings.Repeat("c", 64), SessionID: strings.Repeat("b", 64), StartedMS: ptr(100), EndedMS: nil}}, Observations: []Observation{{ID: strings.Repeat("d", 64), SessionID: strings.Repeat("b", 64), TurnID: strings.Repeat("c", 64), Kind: "message", TimestampMS: 101}}, Usage: []UsageEvent{{ID: strings.Repeat("e", 64), SessionID: strings.Repeat("b", 64), TurnID: strings.Repeat("c", 64), TimestampMS: 101, Semantics: "delta", ScopeID: strings.Repeat("7", 64), ScopeKind: "session", InputTokens: ptr(0), OutputTokens: ptr(5)}}, Outcome: ScanOutcome{Status: "complete", ErrorCount: 0}}
}
func ptr(n int64) *int64 { return &n }

func TestUsageWithoutSourceTimestampLive(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	a.Usage[0].TimestampMS = 0
	a.Usage[0].Semantics = "cumulative"
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	var timestamp sql.NullInt64
	var input, output int64
	if err := s.db.QueryRow(`SELECT timestamp_ms,input_tokens,output_tokens FROM usage_events WHERE id=?`, a.Usage[0].ID).Scan(&timestamp, &input, &output); err != nil || timestamp.Valid || input != 0 || output != 5 {
		t.Fatalf("undated usage: %+v %d %d %v", timestamp, input, output, err)
	}
	if got := counts(t, s); got[4] != 1 {
		t.Fatalf("usage row omitted: %v", got)
	}
	bad := batch(strings.Repeat("9", 64))
	bad.Usage[0].TimestampMS = -1
	if err := s.Apply(ctx, bad); err == nil {
		t.Fatal("negative timestamp accepted")
	}
	if got := counts(t, s); got[0] != 1 || got[4] != 1 {
		t.Fatalf("invalid batch changed live rows: %v", got)
	}
}

// Recreate the two usage tables as a genuine v6 schema while retaining the
// synthetic rows. A version pragma alone does not recreate NOT NULL columns.
func downgradeUsageToV6(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.Exec(`DROP INDEX idx_observations_time`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP INDEX idx_usage_scope`,
		`CREATE TABLE usage_v6 (id TEXT PRIMARY KEY,source_id TEXT NOT NULL REFERENCES sources(source_id) ON DELETE CASCADE,session_id TEXT NOT NULL REFERENCES sessions(id),turn_id TEXT,timestamp_ms INTEGER NOT NULL,semantics TEXT NOT NULL,input_tokens INTEGER,cached_tokens INTEGER,output_tokens INTEGER,reasoning_tokens INTEGER,scope_id TEXT NOT NULL,scope_kind TEXT NOT NULL,ordinal INTEGER NOT NULL,cache_write_tokens INTEGER,FOREIGN KEY(session_id,turn_id) REFERENCES turns(session_id,id))`,
		`INSERT INTO usage_v6 SELECT id,source_id,session_id,turn_id,timestamp_ms,semantics,input_tokens,cached_tokens,output_tokens,reasoning_tokens,scope_id,scope_kind,ordinal,cache_write_tokens FROM usage_events`,
		`DROP TABLE usage_events`, `ALTER TABLE usage_v6 RENAME TO usage_events`,
		`CREATE INDEX idx_usage_scope ON usage_events(scope_kind,scope_id,timestamp_ms,ordinal)`,
		`CREATE TABLE stage_usage_v6 (source_id TEXT NOT NULL REFERENCES replacement_stages(source_id) ON DELETE CASCADE,id TEXT NOT NULL,session_id TEXT NOT NULL,turn_id TEXT,timestamp_ms INTEGER NOT NULL,semantics TEXT NOT NULL,scope_id TEXT NOT NULL,scope_kind TEXT NOT NULL,ordinal INTEGER NOT NULL,input_tokens INTEGER,cached_tokens INTEGER,cache_write_tokens INTEGER,output_tokens INTEGER,reasoning_tokens INTEGER,PRIMARY KEY(source_id,id))`,
		`INSERT INTO stage_usage_v6 SELECT * FROM stage_usage`,
		`DROP TABLE stage_usage`, `ALTER TABLE stage_usage_v6 RENAME TO stage_usage`,
		`PRAGMA user_version=6`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestV6UndatedUsageMigratesToNull(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	live := batch(id)
	if err := s.Apply(ctx, live); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	staged := batch(id)
	staged.Source.Generation++
	staged.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: staged, EOF: true}); err != nil {
		t.Fatal(err)
	}
	downgradeUsageToV6(t, s)
	for _, table := range []string{"usage_events", "stage_usage"} {
		if _, err := s.db.Exec(`UPDATE ` + table + ` SET timestamp_ms=0`); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, table := range []string{"usage_events", "stage_usage"} {
		var timestamp sql.NullInt64
		var output int64
		if err := reopened.db.QueryRow(`SELECT timestamp_ms,output_tokens FROM `+table).Scan(&timestamp, &output); err != nil || timestamp.Valid || output != 5 {
			t.Fatalf("%s retained an invented timestamp: %+v %d %v", table, timestamp, output, err)
		}
	}
}

func TestV6UsageMigrationPreservesEvidenceAndConstraints(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	stage, _, _ := s.Stage(ctx, id)
	downgradeUsageToV6(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if old, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		if old != nil {
			old.Close()
		}
		t.Fatalf("old schema read: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version int
	if err := reopened.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("version: %d %v", version, err)
	}
	for _, tc := range []struct{ table, id string }{{"usage_events", a.Usage[0].ID}, {"stage_usage", next.Usage[0].ID}} {
		var got, scope, semantics string
		var timestamp, input, output int64
		if err := reopened.db.QueryRow(`SELECT id,scope_id,semantics,timestamp_ms,input_tokens,output_tokens FROM `+tc.table+` WHERE id=?`, tc.id).Scan(&got, &scope, &semantics, &timestamp, &input, &output); err != nil || got != tc.id || scope != a.Usage[0].ScopeID || semantics != "delta" || timestamp != 101 || input != 0 || output != 5 {
			t.Fatalf("%s migrated evidence: %q %q %q %d %d %d %v", tc.table, got, scope, semantics, timestamp, input, output, err)
		}
		var notNull int
		rows, err := reopened.db.Query(`PRAGMA table_info(` + tc.table + `)`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var cid, pk int
			var name, typ string
			var defaultValue sql.NullString
			if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
				t.Fatal(err)
			}
			if name == "timestamp_ms" && notNull != 0 {
				t.Fatalf("%s timestamp remains NOT NULL", tc.table)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	if got, ok, err := reopened.Stage(ctx, id); err != nil || !ok || got != stage {
		t.Fatalf("stage metadata: %+v %v", got, err)
	}
	var indexCount int
	if err := reopened.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='idx_usage_scope' AND tbl_name='usage_events'`).Scan(&indexCount); err != nil || indexCount != 1 {
		t.Fatalf("usage index: %d %v", indexCount, err)
	}
	for _, tc := range []struct{ table, parent string }{{"usage_events", "sources"}, {"stage_usage", "replacement_stages"}} {
		rows, err := reopened.db.Query(`PRAGMA foreign_key_list(` + tc.table + `)`)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for rows.Next() {
			var seq, fkID int
			var parent, from, to, onUpdate, onDelete, match string
			if err := rows.Scan(&fkID, &seq, &parent, &from, &to, &onUpdate, &onDelete, &match); err != nil {
				t.Fatal(err)
			}
			if parent == tc.parent && from == "source_id" && onDelete == "CASCADE" {
				found = true
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if !found {
			t.Fatalf("%s lost parent foreign key", tc.table)
		}
	}
	var foreignKeyErrors int
	rows, err := reopened.db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		foreignKeyErrors++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if foreignKeyErrors != 0 {
		t.Fatalf("foreign key errors: %d", foreignKeyErrors)
	}
	if err := reopened.PromoteStage(ctx, stage); err != nil {
		t.Fatalf("promote migrated stage: %v", err)
	}
	if got := counts(t, reopened); got[4] != 1 {
		t.Fatalf("promotion counts: %v", got)
	}
}

func TestV6UsageMigrationRollsBack(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	base, _, _ := s.Cursor(ctx, id)
	next := batch(id)
	next.Source.Generation++
	next.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.RestartStage(ctx, StageBatch{Base: base, Batch: next, EOF: true}); err != nil {
		t.Fatal(err)
	}
	downgradeUsageToV6(t, s)
	if _, err := s.db.Exec(`UPDATE key_verifier SET verifier=? WHERE id=1`, strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if failed, err := Open(ctx, opts); err == nil {
		failed.Close()
		t.Fatal("migration unexpectedly succeeded")
	}
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, indexCount, copied int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 6 {
		t.Fatalf("rollback version: %d %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('usage_events_v7','stage_usage_v7')`).Scan(&copied); err != nil || copied != 0 {
		t.Fatalf("partial tables: %d %v", copied, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='idx_usage_scope'`).Scan(&indexCount); err != nil || indexCount != 1 {
		t.Fatalf("rollback index: %d %v", indexCount, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM usage_events WHERE id=?`, batch(id).Usage[0].ID).Scan(&copied); err != nil || copied != 1 {
		t.Fatalf("rollback evidence: %d %v", copied, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM stage_usage WHERE source_id=? AND id=?`, id, next.Usage[0].ID).Scan(&copied); err != nil || copied != 1 {
		t.Fatalf("rollback staged evidence: %d %v", copied, err)
	}
}

func TestStoredSourcesPrivateEnumeration(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	got, err := s.StoredSources(ctx, "hermes")
	if err != nil || len(got) != 1 || got[0].ID != id || got[0].Harness != "hermes" || got[0].Type != "jsonl" || got[0].Cursor.Offset != 42 {
		t.Fatalf("enumeration: %+v %v", got, err)
	}
	data, err := json.Marshal(got)
	if err != nil || string(data) != "[{}]" {
		t.Fatalf("internal identity exposed: %s %v", data, err)
	}
	if _, err := s.StoredSources(ctx, "invalid"); err == nil {
		t.Fatal("invalid harness accepted")
	}
}
func counts(t *testing.T, s *Store) []int {
	t.Helper()
	out := []int{}
	for _, table := range []string{"sources", "sessions", "turns", "observations", "usage_events", "scan_outcomes"} {
		var n int
		if e := s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); e != nil {
			t.Fatal(e)
		}
		out = append(out, n)
	}
	return out
}
func TestRestartIDsPrivacyAndPermissions(t *testing.T) {
	s, o, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if e := s.Apply(ctx, a); e != nil {
		t.Fatal(e)
	}
	alt, e := s.SourceID("hermes", "jsonl", filepath.Join(o.ConfigDir, "other.jsonl"))
	if e != nil {
		t.Fatal(e)
	}
	if id == alt || id == s.ScopedID("session", "ab", "c") && id == s.ScopedID("session", "a", "bc") {
		t.Fatal("IDs collide")
	}
	if s.ScopedID("session", "ab", "c") == s.ScopedID("session", "a", "bc") {
		t.Fatal("missing length framing")
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	s2, e := Open(ctx, o)
	if e != nil {
		t.Fatal(e)
	}
	defer s2.Close()
	again, e := s2.SourceID("hermes", "jsonl", filepath.Join(filepath.Dir(o.ConfigDir), "synthetic-session.jsonl"))
	if e != nil || again != id {
		t.Fatalf("restart ID: %q %v", again, e)
	}
	if len(counts(t, s2)) != 6 {
		t.Fatal("counts")
	}
	for _, p := range []string{o.ConfigDir, filepath.Join(o.ConfigDir, "identity.key"), o.DBPath} {
		info, e := os.Stat(p)
		if e != nil {
			t.Fatal(e)
		}
		want := os.FileMode(0600)
		if p == o.ConfigDir {
			want = 0700
		}
		if info.Mode().Perm() != want {
			t.Fatalf("%s permission %v", p, info.Mode())
		}
	}
	b, e := os.ReadFile(o.DBPath)
	if e != nil {
		t.Fatal(e)
	}
	for _, needle := range []string{"synthetic-session", "other.jsonl", "secret-prompt", "/Users/"} {
		if strings.Contains(string(b), needle) {
			t.Fatalf("DB leaked %q", needle)
		}
	}
}
func TestAtomicCASRepeatAndReplacement(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if e := s.Apply(ctx, a); e != nil {
		t.Fatal(e)
	}
	if e := s.Apply(ctx, a); !errors.Is(e, ErrConflict) {
		t.Fatalf("retry without expected cursor must conflict: %v", e)
	}
	for i, n := range counts(t, s) {
		if n != 1 {
			t.Fatalf("table %d count %d", i, n)
		}
	}
	c, ok, e := s.Cursor(ctx, id)
	if e != nil || !ok {
		t.Fatalf("cursor %v %v", ok, e)
	}
	changed := batch(id)
	changed.Source.Generation = 2
	changed.Source.Offset = 9
	changed.Source.Fingerprint = strings.Repeat("f", 64)
	changed.Observations[0].ID = strings.Repeat("1", 64)
	changed.Usage[0].ID = strings.Repeat("2", 64)
	changed.Expected = &c
	changed.Replace = true
	changed.Sessions[0].ID = strings.Repeat("3", 64)
	changed.Turns[0].SessionID = changed.Sessions[0].ID
	changed.Turns[0].ID = strings.Repeat("4", 64)
	changed.Observations[0].SessionID = changed.Sessions[0].ID
	changed.Observations[0].TurnID = changed.Turns[0].ID
	changed.Usage[0].SessionID = changed.Sessions[0].ID
	changed.Usage[0].TurnID = changed.Turns[0].ID
	bad := changed
	bad.Usage = []UsageEvent{{ID: "invalid"}}
	if e = s.Apply(ctx, bad); e == nil {
		t.Fatal("invalid batch accepted")
	}
	c2, _, _ := s.Cursor(ctx, id)
	if c2 != c {
		t.Fatal("rollback changed cursor")
	}
	if e = s.Apply(ctx, changed); e != nil {
		t.Fatal(e)
	}
	if e = s.Apply(ctx, changed); !errors.Is(e, ErrConflict) {
		t.Fatalf("stale CAS: %v", e)
	}
	for i, n := range counts(t, s) {
		if n != 1 {
			t.Fatalf("replacement table %d count %d", i, n)
		}
	}
}
func TestNullableUsageAndPartialOutcome(t *testing.T) {
	s, _, id := fixture(t)
	a := batch(id)
	a.Outcome = ScanOutcome{Status: "partial", ErrorCount: 2}
	a.Usage[0].InputTokens = nil
	a.Usage[0].CachedTokens = nil
	a.Usage[0].ReasoningTokens = nil
	if e := s.Apply(context.Background(), a); e != nil {
		t.Fatal(e)
	}
	var input, cached, output, reasoning sql.NullInt64
	var semantics string
	if e := s.db.QueryRow("SELECT input_tokens,cached_tokens,output_tokens,reasoning_tokens,semantics FROM usage_events").Scan(&input, &cached, &output, &reasoning, &semantics); e != nil {
		t.Fatal(e)
	}
	if input.Valid || cached.Valid || reasoning.Valid || !output.Valid || output.Int64 != 5 || semantics != "delta" {
		t.Fatal("nullable token semantics lost")
	}
}
func TestMigrationAndMissingKey(t *testing.T) {
	s, o, _ := fixture(t)
	s.Close()
	if e := os.Remove(filepath.Join(o.ConfigDir, "identity.key")); e != nil {
		t.Fatal(e)
	}
	if _, e := Open(context.Background(), o); e == nil {
		t.Fatal("existing DB opened without key")
	}
	o.DBPath = filepath.Join(t.TempDir(), "new.sqlite")
	s, e := Open(context.Background(), o)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.db.Exec("PRAGMA user_version=999"); e != nil {
		t.Fatal(e)
	}
	s.Close()
	if _, e = Open(context.Background(), o); e == nil {
		t.Fatal("future schema accepted")
	}
}
func TestRejectsUntrustedMetadata(t *testing.T) {
	s, _, id := fixture(t)
	a := batch(id)
	a.Source.Harness = "secret prompt"
	if e := s.Apply(context.Background(), a); e == nil {
		t.Fatal("raw metadata accepted")
	}
	a = batch(id)
	a.Outcome.Status = "/private/absolute/path"
	if e := s.Apply(context.Background(), a); e == nil {
		t.Fatal("path accepted")
	}
}

func TestWriteFailureRollsBackReplacement(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, err := s.Cursor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_usage BEFORE INSERT ON usage_events BEGIN SELECT RAISE(FAIL, 'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	b := batch(id)
	b.Expected = &old
	b.Source.Generation++
	b.Source.Offset++
	b.Replace = true
	if err := s.Apply(ctx, b); err == nil {
		t.Fatal("write should fail")
	}
	got, _, err := s.Cursor(ctx, id)
	if err != nil || got != old {
		t.Fatalf("cursor after rollback: %+v %v", got, err)
	}
	for i, n := range counts(t, s) {
		if n != 1 {
			t.Fatalf("table %d after rollback: %d", i, n)
		}
	}
}

func TestConcurrentWritersConflict(t *testing.T) {
	s, opts, id := fixture(t)
	other, err := Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	a := batch(id)
	if err := s.Apply(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	before, _, err := other.Cursor(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	a.Expected = &before
	a.Source.Offset++
	if err := s.Apply(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if err := other.Apply(context.Background(), a); !errors.Is(err, ErrConflict) {
		t.Fatalf("second writer: %v", err)
	}
}

func TestAppendPreservesEarlierRowsAndUpdatesLateState(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	b := batch(id)
	b.Expected = &old
	b.Source.Offset = 84
	b.Source.Fingerprint = strings.Repeat("f", 64)
	b.Sessions[0].EndedMS = ptr(300)
	b.Turns[0].EndedMS = ptr(290)
	b.Observations[0].ID = strings.Repeat("1", 64)
	b.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	got := counts(t, s)
	for i, want := range []int{1, 1, 1, 2, 2, 1} {
		if got[i] != want {
			t.Fatalf("table %d count %d, want %d", i, got[i], want)
		}
	}
	var end, turnEnd int64
	if err := s.db.QueryRow(`SELECT ended_ms FROM sessions WHERE id=?`, a.Sessions[0].ID).Scan(&end); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT ended_ms FROM turns WHERE id=?`, a.Turns[0].ID).Scan(&turnEnd); err != nil {
		t.Fatal(err)
	}
	if end != 300 || turnEnd != 290 {
		t.Fatalf("late lifecycle lost: %d %d", end, turnEnd)
	}
}

func TestLateUsageUpdateWithoutResendingParents(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	b := Batch{Source: a.Source, Expected: &old, Outcome: a.Outcome,
		Usage: []UsageEvent{{ID: a.Usage[0].ID, SessionID: a.Sessions[0].ID, TurnID: a.Turns[0].ID, TimestampMS: 102, Semantics: "delta", ScopeID: a.Usage[0].ScopeID, ScopeKind: "session", OutputTokens: ptr(9)}}}
	b.Source.Offset++
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	var output int64
	if err := s.db.QueryRow(`SELECT output_tokens FROM usage_events WHERE id=?`, a.Usage[0].ID).Scan(&output); err != nil {
		t.Fatal(err)
	}
	if output != 9 || counts(t, s)[4] != 1 {
		t.Fatalf("usage replaced incorrectly: %d", output)
	}
}

func TestLifecycleStatusAndPartialCodeRoundtrip(t *testing.T) {
	s, _, id := fixture(t)
	a := batch(id)
	a.Sessions[0].Status = "active"
	a.Turns[0].Status = "partial"
	a.Outcome = ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "parse"}
	a.Usage[0].InputTokens = nil
	if err := s.Apply(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	var session, turn, code string
	var input sql.NullInt64
	if err := s.db.QueryRow(`SELECT status FROM sessions`).Scan(&session); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT status FROM turns`).Scan(&turn); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT error_code FROM scan_outcomes`).Scan(&code); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT input_tokens FROM usage_events`).Scan(&input); err != nil {
		t.Fatal(err)
	}
	if session != "active" || turn != "partial" || code != "parse" || input.Valid {
		t.Fatalf("status/code/null lost: %q %q %q %v", session, turn, code, input)
	}
	a.Outcome.ErrorCode = "/secret/path"
	if err := s.Apply(context.Background(), a); err == nil {
		t.Fatal("raw error code accepted")
	}
}

func TestNewGenerationSweepRetainsHistory(t *testing.T) {
	s, _, id := fixture(t)
	a := batch(id)
	a.Source.Type = "sqlite"
	a.Source.SourceIdentity = strings.Repeat("8", 64)
	if err := s.Apply(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(context.Background(), id)
	b := batch(id)
	b.Source.Type = "sqlite"
	b.Source.SourceIdentity = old.SourceIdentity
	b.Expected = &old
	b.Source.Generation++
	b.Source.Offset = 0
	if err := s.Apply(context.Background(), b); err != nil {
		t.Fatalf("new sweep: %v", err)
	}
	if got := counts(t, s); got[3] != 1 {
		t.Fatalf("history lost: %v", got)
	}
}

func TestCrossSourceCollisionRollsBack(t *testing.T) {
	s, o, id := fixture(t)
	a := batch(id)
	if err := s.Apply(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	second, err := s.SourceID("hermes", "jsonl", filepath.Join(o.ConfigDir, "other.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	b := batch(second)
	if err := s.Apply(context.Background(), b); err == nil {
		t.Fatal("cross-source ID reuse accepted")
	}
	if _, exists, err := s.Cursor(context.Background(), second); err != nil || exists {
		t.Fatalf("partial write: exists=%v err=%v", exists, err)
	}
	if got := counts(t, s); got[0] != 1 || got[1] != 1 {
		t.Fatalf("collision changed rows: %v", got)
	}
}

func TestExistingDBParentPermissionsUnchanged(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "shared")
	if err := os.Mkdir(parent, 0755); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), Options{ConfigDir: filepath.Join(dir, "private"), DBPath: filepath.Join(parent, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0755 {
		t.Fatalf("changed caller's directory permissions: %v", info.Mode().Perm())
	}
}

func TestExistingConfigDirectoryPermissionsAreNotChanged(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), Options{ConfigDir: parent, DBPath: filepath.Join(parent, "activity.sqlite")})
	if s != nil {
		s.Close()
	}
	if err == nil {
		t.Fatal("accepted a non-private identity directory")
	}
	info, statErr := os.Stat(parent)
	if statErr != nil || info.Mode().Perm() != 0755 {
		t.Fatalf("changed caller-owned directory permissions: %v", statErr)
	}
	if _, statErr = os.Stat(filepath.Join(parent, "activity.sqlite")); !os.IsNotExist(statErr) {
		t.Fatal("created database despite an unsafe identity directory")
	}
}

func TestSourceIDStableAcrossSymlinkRetarget(t *testing.T) {
	s, _, _ := fixture(t)
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	for _, name := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "first"), link); err != nil {
		t.Fatal(err)
	}
	first, err := s.SourceID("hermes", "jsonl", link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "second"), link); err != nil {
		t.Fatal(err)
	}
	second, err := s.SourceID("hermes", "jsonl", link)
	if err != nil || first != second {
		t.Fatalf("symlink retarget changed identity: %v", err)
	}
}

func TestLateLifecycleOnlyUpdateKeepsHistory(t *testing.T) {
	s, _, id := fixture(t)
	a := batch(id)
	ctx := context.Background()
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	b := Batch{Source: a.Source, Expected: &old, Outcome: a.Outcome,
		Sessions: []Session{{ID: a.Sessions[0].ID, StartedMS: ptr(100), EndedMS: ptr(400), Status: "complete"}},
		Turns:    []Turn{{ID: a.Turns[0].ID, SessionID: a.Sessions[0].ID, StartedMS: ptr(100), EndedMS: ptr(390), Status: "complete"}}}
	b.Source.Offset++
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	got := counts(t, s)
	for i, n := range got {
		if n != 1 {
			t.Fatalf("table %d lost history: %v", i, got)
		}
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM sessions WHERE id=?`, a.Sessions[0].ID).Scan(&status); err != nil || status != "complete" {
		t.Fatalf("session status %q: %v", status, err)
	}
}

func TestForeignSourceReferenceRejected(t *testing.T) {
	s, o, id := fixture(t)
	a := batch(id)
	ctx := context.Background()
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	other, err := s.SourceID("hermes", "jsonl", filepath.Join(o.ConfigDir, "other.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	b := batch(other)
	b.Sessions = nil
	b.Turns = nil
	b.Observations = nil
	b.Usage[0].ID = strings.Repeat("9", 64)
	b.Usage[0].SessionID = strings.Repeat("8", 64) // nonexistent parent
	if err := s.Apply(ctx, b); err == nil {
		t.Fatal("foreign session/turn accepted")
	}
	if _, found, err := s.Cursor(ctx, other); err != nil || found {
		t.Fatalf("foreign reference partially wrote source: %v %v", found, err)
	}
}

func TestDifferentKeysAndScopesSeparateIdentity(t *testing.T) {
	a, _, _ := fixture(t)
	b, _, _ := fixture(t)
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	aID, err := a.SourceID("hermes", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	bID, err := b.SourceID("hermes", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	otherType, err := a.SourceID("hermes", "json", path)
	if err != nil {
		t.Fatal(err)
	}
	otherHarness, err := a.SourceID("codex", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	if aID == bID || aID == otherType || aID == otherHarness || a.ScopedID("turn", "x") == a.ScopedID("session", "x") {
		t.Fatal("identity scope or key not isolated")
	}
}

func TestSharedIdentityAndSourceReplacement(t *testing.T) {
	s, o, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	other, _ := s.SourceID("hermes", "jsonl", filepath.Join(o.ConfigDir, "other"))
	b := batch(other)
	b.Observations[0].ID = strings.Repeat("1", 64)
	b.Usage = nil
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	if got := counts(t, s); got[0] != 2 || got[1] != 1 || got[2] != 1 || got[3] != 2 {
		t.Fatalf("shared: %v", got)
	}
	old, _, _ := s.Cursor(ctx, id)
	replacement := batch(id)
	replacement.Expected = &old
	replacement.Replace = true
	replacement.Source.Generation++
	replacement.Observations = nil
	replacement.Usage = nil
	replacement.Sessions = nil
	replacement.Turns = nil
	if err := s.Apply(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if got := counts(t, s); got[1] != 1 || got[2] != 1 || got[3] != 1 || got[4] != 0 {
		t.Fatalf("replacement: %v", got)
	}
}
func TestCodexLifecycleRoundtrip(t *testing.T) {
	for _, status := range []string{"completed", "aborted", "incomplete", "conflicting"} {
		t.Run(status, func(t *testing.T) {
			s, _, id := fixture(t)
			a := batch(id)
			a.Sessions[0].Status = status
			a.Turns[0].Status = status
			if err := s.Apply(context.Background(), a); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := s.db.QueryRow("SELECT status FROM turns").Scan(&got); err != nil || got != status {
				t.Fatalf("%q %v", got, err)
			}
		})
	}
}
func TestPartialReplaceFailsWithoutMutation(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	b := batch(id)
	b.Expected = &old
	b.Replace = true
	b.Source.Generation++
	b.Outcome.Status = "partial"
	b.Outcome.ErrorCount = 1
	b.Observations = nil
	if err := s.Apply(ctx, b); err == nil {
		t.Fatal("partial replacement accepted")
	}
	got, _, _ := s.Cursor(ctx, id)
	if got != old || counts(t, s)[3] != 1 {
		t.Fatal("recoverable history lost")
	}
	b.Outcome.Status = "complete"
	b.Outcome.ErrorCount = 0
	b.Source.Status = "partial"
	if err := s.Apply(ctx, b); err == nil {
		t.Fatal("partial source replacement accepted")
	}
	b.Source.Status = "complete"
	b.Outcome.ErrorCount = 1
	if err := s.Apply(ctx, b); err == nil {
		t.Fatal("errored replacement accepted")
	}
}
func TestCursorIdentityCASAndNewSweep(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	a.Source.SourceSize = 123
	a.Source.SourceIdentity = strings.Repeat("9", 64)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	if old.SourceSize != 123 || old.SourceIdentity != a.Source.SourceIdentity {
		t.Fatalf("cursor: %+v", old)
	}
	b := batch(id)
	b.Expected = &old
	b.Source.Generation++
	b.Source.Offset = 0
	b.Source.SourceSize = 456
	b.Source.SourceIdentity = strings.Repeat("8", 64)
	b.Replace = true
	b.Observations[0].ID = strings.Repeat("1", 64)
	b.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	if got := counts(t, s); got[3] != 1 || got[4] != 1 {
		t.Fatalf("replacement history: %v", got)
	}
	if err := s.Apply(ctx, b); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale CAS: %v", err)
	}
}
func TestKeySwapRejected(t *testing.T) {
	s, o, _ := fixture(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(o.ConfigDir, "identity.key")
	if err := os.WriteFile(key, []byte(strings.Repeat("x", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(context.Background(), o); err == nil {
		other.Close()
		t.Fatal("key swap accepted")
	}
}

func TestNilExpectedSameCursorWithNewRowsConflicts(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	b := batch(id)
	b.Observations[0].ID = strings.Repeat("1", 64)
	b.Usage[0].ID = strings.Repeat("2", 64)
	if err := s.Apply(ctx, b); !errors.Is(err, ErrConflict) {
		t.Fatalf("nil expected silently lost new rows: %v", err)
	}
	if got := counts(t, s); got[3] != 1 || got[4] != 1 {
		t.Fatalf("rejected batch changed rows: %v", got)
	}
	current, ok, err := s.Cursor(ctx, id)
	if err != nil || !ok {
		t.Fatalf("reread: %v %v", ok, err)
	}
	b.Expected = &current
	b.Source.Offset++
	if err := s.Apply(ctx, b); err != nil {
		t.Fatalf("CAS retry failed: %v", err)
	}
	if got := counts(t, s); got[3] != 2 || got[4] != 2 {
		t.Fatalf("CAS retry lost rows: %v", got)
	}
}

func TestJSONResetRequiresCompleteReplacement(t *testing.T) {
	for _, typ := range []string{"jsonl", "json"} {
		t.Run(typ, func(t *testing.T) {
			s, _, id := fixture(t)
			ctx := context.Background()
			a := batch(id)
			a.Source.Type = typ
			a.Source.SourceIdentity = strings.Repeat("8", 64)
			if err := s.Apply(ctx, a); err != nil {
				t.Fatal(err)
			}
			old, _, _ := s.Cursor(ctx, id)
			reset := batch(id)
			reset.Source.Type = typ
			reset.Expected = &old
			reset.Source.Generation++
			reset.Source.Offset = 10
			reset.Source.SourceIdentity = strings.Repeat("9", 64)
			reset.Source.Fingerprint = strings.Repeat("f", 64)
			reset.Source.Status = "partial"
			reset.Outcome = ScanOutcome{Status: "partial", ErrorCount: 1, ErrorCode: "parse"}
			reset.Observations[0].ID = strings.Repeat("1", 64)
			reset.Usage[0].ID = strings.Repeat("2", 64)
			generationOnly := reset
			generationOnly.Source.SourceIdentity = old.SourceIdentity
			if err := s.Apply(ctx, generationOnly); !errors.Is(err, ErrConflict) {
				t.Fatalf("generation advanced without complete Replace: %v", err)
			}
			if err := s.Apply(ctx, reset); !errors.Is(err, ErrConflict) {
				t.Fatalf("partial reset without Replace: %v", err)
			}
			if got, _, _ := s.Cursor(ctx, id); got != old {
				t.Fatalf("partial reset advanced cursor: %+v", got)
			}
			if got := counts(t, s); got[3] != 1 || got[4] != 1 {
				t.Fatalf("partial reset changed rows: %v", got)
			}
			// Report the failed scan while keeping the last replayable cursor.
			status := Batch{Source: a.Source, Expected: &old, Outcome: reset.Outcome}
			status.Source.Status = "partial"
			if err := s.Apply(ctx, status); err != nil {
				t.Fatalf("status-only partial update: %v", err)
			}
			preserved, _, _ := s.Cursor(ctx, id)
			if preserved.Generation != old.Generation || preserved.Offset != old.Offset || preserved.Fingerprint != old.Fingerprint || preserved.SourceSize != old.SourceSize || preserved.SourceIdentity != old.SourceIdentity || preserved.Status != "partial" {
				t.Fatalf("old replay cursor not preserved: %+v", preserved)
			}
			var outcomeStatus, errorCode string
			var outcomeGeneration, errorCount int64
			if err := s.db.QueryRow(`SELECT generation,status,error_count,error_code FROM scan_outcomes WHERE source_id=?`, id).Scan(&outcomeGeneration, &outcomeStatus, &errorCount, &errorCode); err != nil || outcomeGeneration != old.Generation || outcomeStatus != "partial" || errorCount != 1 || errorCode != "parse" {
				t.Fatalf("outcome: %d %q %d %q %v", outcomeGeneration, outcomeStatus, errorCount, errorCode, err)
			}
			// A same-generation identity change is also a reset, not an append.
			sameGeneration := reset
			sameGeneration.Expected = &preserved
			sameGeneration.Source.Generation = preserved.Generation
			sameGeneration.Source.Offset = preserved.Offset + 1
			if err := s.Apply(ctx, sameGeneration); !errors.Is(err, ErrConflict) {
				t.Fatalf("same-generation identity replacement: %v", err)
			}
			reset.Expected = &preserved
			reset.Replace = true
			reset.Source.Status = "complete"
			reset.Outcome = ScanOutcome{Status: "complete"}
			if err := s.Apply(ctx, reset); err != nil {
				t.Fatalf("full replay: %v", err)
			}
			if got, _, _ := s.Cursor(ctx, id); got != reset.Source.CursorState {
				t.Fatalf("replacement cursor: %+v", got)
			}
			if got := counts(t, s); got[3] != 1 || got[4] != 1 {
				t.Fatalf("replacement duplicated rows: %v", got)
			}
			var rowID string
			if err := s.db.QueryRow(`SELECT id FROM observations WHERE source_id=?`, id).Scan(&rowID); err != nil || rowID != reset.Observations[0].ID {
				t.Fatalf("old observation not replaced: %q %v", rowID, err)
			}
		})
	}
}

func TestSQLiteSweepRejectsChangedIdentityWithoutReplacement(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	a.Source.Type = "sqlite"
	a.Source.SourceIdentity = strings.Repeat("8", 64)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	b := batch(id)
	b.Source.Type = "sqlite"
	b.Expected = &old
	b.Source.Generation++
	b.Source.SourceIdentity = strings.Repeat("9", 64)
	if err := s.Apply(ctx, b); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed SQLite source identity accepted as sweep: %v", err)
	}
}

func TestReaderCursorSourceIdentitySurvivesStoreReopen(t *testing.T) {
	s, opts, _ := fixture(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	id, err := s.SourceID("hermes", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{\"n\":1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	lines := 0
	read, err := ai.ReadClockoliJSONLSource(ctx, path, ai.ClockoliJSONLCursor{}, func(_ int64, _ bool, _ []byte) error {
		lines++
		return nil
	})
	if err != nil || read.Reset || read.Partial || lines != 1 || !digest(read.Cursor.SourceID) {
		t.Fatalf("initial read: reset=%v partial=%v lines=%d identityDigest=%v err=%v", read.Reset, read.Partial, lines, digest(read.Cursor.SourceID), err)
	}
	b := batch(id)
	b.Source.Offset = read.Cursor.Offset
	b.Source.Fingerprint = read.Cursor.PrefixSHA256
	b.Source.SourceSize = read.Cursor.SourceSize
	b.Source.SourceIdentity = read.Cursor.SourceID
	if err := s.Apply(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	c, ok, err := reopened.Cursor(ctx, id)
	if err != nil || !ok || c.SourceIdentity != read.Cursor.SourceID {
		t.Fatalf("reopened source identity mismatch: found=%v err=%v", ok, err)
	}
	lines = 0
	again, err := ai.ReadClockoliJSONLSource(ctx, path, ai.ClockoliJSONLCursor{Offset: c.Offset, PrefixSHA256: c.Fingerprint, SourceSize: c.SourceSize, SourceID: c.SourceIdentity}, func(_ int64, _ bool, _ []byte) error {
		lines++
		return nil
	})
	if err != nil || again.Reset || again.Partial || lines != 0 || again.Cursor != read.Cursor {
		t.Fatalf("unchanged source re-emitted lines: reset=%v partial=%v lines=%d err=%v", again.Reset, again.Partial, lines, err)
	}
}

func TestRoleAndUsageGroupingRoundtrip(t *testing.T) {
	s, opts, id := fixture(t)
	a := batch(id)
	a.Observations[0].Role = "assistant"
	a.Usage[0].ScopeKind = "message"
	a.Usage[0].ScopeID = s.ScopedID("usage-message", "synthetic-private-message")
	a.Usage[0].Ordinal = 17
	a.Usage[0].CacheWriteTokens = ptr(3)
	if err := s.Apply(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	var role, kind, scope string
	var ordinal int64
	var write sql.NullInt64
	if err := s.db.QueryRow(`SELECT role FROM observations WHERE id=?`, a.Observations[0].ID).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT scope_kind,scope_id,ordinal,cache_write_tokens FROM usage_events WHERE id=?`, a.Usage[0].ID).Scan(&kind, &scope, &ordinal, &write); err != nil {
		t.Fatal(err)
	}
	if role != "assistant" || kind != "message" || scope != a.Usage[0].ScopeID || ordinal != 17 || !write.Valid || write.Int64 != 3 {
		t.Fatalf("group lost: %q %q %q %d %v", role, kind, scope, ordinal, write)
	}
	content, err := os.ReadFile(opts.DBPath)
	if err != nil || strings.Contains(string(content), "synthetic-private-message") {
		t.Fatalf("raw scope leaked: %v", err)
	}
	old, _, _ := s.Cursor(context.Background(), id)
	a.Expected = &old
	a.Source.Offset++
	a.Observations[0].Role = "tool"
	a.Usage[0].ScopeKind = "session"
	a.Usage[0].ScopeID = s.ScopedID("usage-session", "synthetic-private-session")
	a.Usage[0].Ordinal = 18
	a.Usage[0].CacheWriteTokens = nil
	if err := s.Apply(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT scope_kind,scope_id,ordinal,cache_write_tokens FROM usage_events WHERE id=?`, a.Usage[0].ID).Scan(&kind, &scope, &ordinal, &write); err != nil || kind != "session" || scope != a.Usage[0].ScopeID || ordinal != 18 || write.Valid {
		t.Fatalf("group upsert: %q %q %d %v %v", kind, scope, ordinal, write, err)
	}
	if err := s.db.QueryRow(`SELECT role FROM observations WHERE id=?`, a.Observations[0].ID).Scan(&role); err != nil || role != "tool" {
		t.Fatalf("role upsert: %q %v", role, err)
	}
}

func TestRejectsUntrustedGroupingWithoutMutation(t *testing.T) {
	s, _, id := fixture(t)
	for name, change := range map[string]func(*Batch){
		"raw role":         func(b *Batch) { b.Observations[0].Role = "/private/message" },
		"raw scope":        func(b *Batch) { b.Usage[0].ScopeID = "native-owner-id" },
		"missing scope":    func(b *Batch) { b.Usage[0].ScopeID = "" },
		"legacy kind":      func(b *Batch) { b.Usage[0].ScopeKind = "legacy" },
		"raw kind":         func(b *Batch) { b.Usage[0].ScopeKind = "native" },
		"negative ordinal": func(b *Batch) { b.Usage[0].Ordinal = -1 },
		"negative write":   func(b *Batch) { b.Usage[0].CacheWriteTokens = ptr(-1) },
	} {
		t.Run(name, func(t *testing.T) {
			b := batch(id)
			change(&b)
			if err := s.Apply(context.Background(), b); err == nil {
				t.Fatal("invalid grouping accepted")
			}
			if got := counts(t, s); got[0] != 0 || got[3] != 0 || got[4] != 0 {
				t.Fatalf("partial write: %v", got)
			}
		})
	}
}

func TestOwnerScopeAndSameTimeOrdinal(t *testing.T) {
	s, _, id := fixture(t)
	a := batch(id)
	a.Observations[0].Role = "user"
	a.Usage[0].ScopeKind = "owner"
	a.Usage[0].ScopeID = s.ScopedID("usage-owner", "synthetic-native-owner")
	a.Usage[0].Ordinal = 12
	second := a.Usage[0]
	second.ID = strings.Repeat("6", 64)
	second.Ordinal = 11
	a.Usage = append(a.Usage, second)
	if err := s.Apply(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT id FROM usage_events WHERE scope_kind=? AND scope_id=? ORDER BY timestamp_ms,ordinal`, "owner", a.Usage[0].ScopeID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for _, want := range []string{second.ID, a.Usage[0].ID} {
		if !rows.Next() {
			t.Fatal("missing ordered event")
		}
		var got string
		if err := rows.Scan(&got); err != nil || got != want {
			t.Fatalf("same-time order %q want %q: %v", got, want, err)
		}
	}
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("extra/failed events: %v", rows.Err())
	}
}

func dropV6Indexes(t *testing.T, s *Store) {
	t.Helper()
	for _, index := range []string{"idx_observations_time", "idx_source_turns_turn_id", "idx_source_sessions_session_id", "idx_observations_turn_id", "idx_observations_session_id"} {
		if _, err := s.db.Exec(`DROP INDEX ` + index); err != nil {
			t.Fatal(err)
		}
	}
}

func downgradeToV1(t *testing.T, s *Store) {
	t.Helper()
	dropV6Indexes(t, s)
	for _, q := range []string{`DROP INDEX idx_usage_scope`, `ALTER TABLE source_sessions DROP COLUMN started_ms`, `ALTER TABLE source_sessions DROP COLUMN ended_ms`, `ALTER TABLE source_sessions DROP COLUMN status`, `ALTER TABLE source_turns DROP COLUMN started_ms`, `ALTER TABLE source_turns DROP COLUMN ended_ms`, `ALTER TABLE source_turns DROP COLUMN status`, `ALTER TABLE observations DROP COLUMN role`, `ALTER TABLE usage_events DROP COLUMN scope_id`, `ALTER TABLE usage_events DROP COLUMN scope_kind`, `ALTER TABLE usage_events DROP COLUMN ordinal`, `ALTER TABLE usage_events DROP COLUMN cache_write_tokens`, `PRAGMA user_version=1`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("synthetic v1 fixture: %v", err)
		}
	}
}

func TestV1MigrationPreservesRowsAndMarksUsageAmbiguous(t *testing.T) {
	s, opts, id := fixture(t)
	a := batch(id)
	a.Usage[0].CachedTokens = ptr(2)
	a.Usage[0].ReasoningTokens = ptr(1)
	if err := s.Apply(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	downgradeToV1(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version int
	var role, kind, scope, usageID string
	var ordinal int64
	var write sql.NullInt64
	if err := reopened.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("version %d: %v", version, err)
	}
	if err := reopened.db.QueryRow(`SELECT role FROM observations WHERE id=?`, a.Observations[0].ID).Scan(&role); err != nil || role != "" {
		t.Fatalf("role %q: %v", role, err)
	}
	if err := reopened.db.QueryRow(`SELECT id,scope_kind,scope_id,ordinal,cache_write_tokens FROM usage_events WHERE id=?`, a.Usage[0].ID).Scan(&usageID, &kind, &scope, &ordinal, &write); err != nil || usageID != a.Usage[0].ID || kind != "legacy" || scope != "" || ordinal != 0 || write.Valid {
		t.Fatalf("usage %q %q %q %d %v: %v", usageID, kind, scope, ordinal, write, err)
	}
	if got := counts(t, reopened); got[0] != 1 || got[3] != 1 || got[4] != 1 {
		t.Fatalf("lost rows: %v", got)
	}
	var obsID, sessionID, turnID string
	if err := reopened.db.QueryRow(`SELECT id,session_id,turn_id FROM observations`).Scan(&obsID, &sessionID, &turnID); err != nil || obsID != a.Observations[0].ID || sessionID != a.Sessions[0].ID || turnID != a.Turns[0].ID {
		t.Fatalf("migrated identity: %q %q %q: %v", obsID, sessionID, turnID, err)
	}
	var input, cached, output, reasoning int64
	if err := reopened.db.QueryRow(`SELECT input_tokens,cached_tokens,output_tokens,reasoning_tokens FROM usage_events`).Scan(&input, &cached, &output, &reasoning); err != nil || input != 0 || cached != 2 || output != 5 || reasoning != 1 {
		t.Fatalf("migrated native counters: %d %d %d %d: %v", input, cached, output, reasoning, err)
	}
	if _, found, err := reopened.Cursor(context.Background(), id); err != nil || !found {
		t.Fatalf("lost cursor: %v %v", found, err)
	}
}

func TestV1MigrationFailureRollsBack(t *testing.T) {
	s, opts, _ := fixture(t)
	downgradeToV1(t, s)
	if _, err := s.db.Exec(`CREATE TABLE idx_usage_scope (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if other, err := Open(context.Background(), opts); err == nil {
		other.Close()
		t.Fatal("migration unexpectedly succeeded")
	}
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, columns int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("failed migration version %d: %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('observations') WHERE name='role'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("failed migration changed schema: %d %v", columns, err)
	}
}

func TestOpenExistingNeverCreatesAndRejectsUnsafeFiles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	o := Options{ConfigDir: filepath.Join(root, "absent"), DBPath: filepath.Join(root, "missing", "activity.sqlite")}
	if _, err := OpenExisting(ctx, o); !errors.Is(err, ErrUninitialized) {
		t.Fatalf("missing files: %v", err)
	}
	for _, p := range []string{o.ConfigDir, filepath.Dir(o.DBPath)} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("created %q: %v", p, err)
		}
	}
	s, o, _ := fixture(t)
	s.Close()
	key := filepath.Join(o.ConfigDir, "identity.key")
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExisting(ctx, o); !errors.Is(err, ErrUninitialized) {
		t.Fatalf("missing key: %v", err)
	}
	if _, err := os.Lstat(key); !os.IsNotExist(err) {
		t.Fatal("recreated key")
	}
	if err := os.Symlink(o.DBPath, key); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExisting(ctx, o); err == nil || errors.Is(err, ErrUninitialized) {
		t.Fatalf("symlink accepted: %v", err)
	}
}

func TestOpenExistingReadOnlyWALAndSummary(t *testing.T) {
	s, o, id := fixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	a := batch(id)
	a.Outcome = ScanOutcome{Status: "partial", ErrorCount: 2, ErrorCode: "parse"}
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenExisting(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	summary, err := reader.Summary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Sources != 1 || summary.Sessions != 1 || summary.Turns != 1 || summary.Observations != 1 || summary.UsageEvents != 1 || summary.Complete || !summary.Partial || summary.Unavailable || len(summary.Outcomes) != 1 || summary.Outcomes[0].Status != "partial" || summary.Outcomes[0].Count != 1 || summary.Outcomes[0].ErrorCount != 2 {
		t.Fatalf("summary: %+v", summary)
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{id, a.Source.Fingerprint, a.Sessions[0].ID, o.ConfigDir, o.DBPath, a.Usage[0].ScopeID} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("leaked private metadata: %s", encoded)
		}
	}
	if err := reader.Apply(ctx, a); err == nil {
		t.Fatal("read-only store wrote")
	}
	old, _, err := s.Cursor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	a.Expected = &old
	a.Source.Offset++
	a.Observations[0].ID = strings.Repeat("1", 64)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	summary, err = reader.Summary(ctx)
	if err != nil || summary.Observations != 2 {
		t.Fatalf("WAL visibility: %+v %v", summary, err)
	}
}

func TestSummaryUnavailableAndUnsafePermissions(t *testing.T) {
	s, o, id := fixture(t)
	ctx := context.Background()
	reader, err := OpenExisting(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := reader.Summary(ctx)
	reader.Close()
	if err != nil || !empty.Unavailable || empty.Complete {
		t.Fatalf("empty summary: %+v %v", empty, err)
	}
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM scan_outcomes`); err != nil {
		t.Fatal(err)
	}
	reader, err = OpenExisting(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	unavailable, err := reader.Summary(ctx)
	reader.Close()
	if err != nil || !unavailable.Unavailable || unavailable.Complete || len(unavailable.Outcomes) != 1 || unavailable.Outcomes[0].Status != "unavailable" {
		t.Fatalf("missing outcome: %+v %v", unavailable, err)
	}
	if err := os.Chmod(o.DBPath, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExisting(ctx, o); err == nil {
		t.Fatal("unsafe database permissions accepted")
	}
	info, err := os.Stat(o.DBPath)
	if err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("read changed permissions: %v %v", info, err)
	}
}

func TestSummaryGroupsOutcomesByHarnessTypeAndStatus(t *testing.T) {
	s, o, id := fixture(t)
	ctx := context.Background()
	first := batch(id)
	first.Sessions, first.Turns, first.Observations, first.Usage = nil, nil, nil, nil
	if err := s.Apply(ctx, first); err != nil {
		t.Fatal(err)
	}
	for _, harness := range []string{"hermes", "claude"} {
		for _, status := range []string{"complete", "partial"} {
			other, err := s.SourceID(harness, "sqlite", filepath.Join(o.ConfigDir, harness+status))
			if err != nil {
				t.Fatal(err)
			}
			b := Batch{Source: Source{ID: other, Harness: harness, Type: "sqlite", Generation: 1, Fingerprint: strings.Repeat("a", 64), Status: status}, Outcome: ScanOutcome{Status: status}}
			if err := s.Apply(ctx, b); err != nil {
				t.Fatal(err)
			}
		}
	}
	reader, err := OpenExisting(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	got, err := reader.Summary(ctx)
	if err != nil || got.Sources != 5 || len(got.Outcomes) != 5 || !got.Partial || got.Complete || got.Unavailable {
		t.Fatalf("groups: %+v %v", got, err)
	}
	for _, group := range got.Outcomes {
		if group.Count != 1 || group.Harness == "" || group.Type == "" {
			t.Fatalf("invalid group: %+v", group)
		}
	}
	if _, err := s.db.Exec(`UPDATE sources SET harness='private/secret' WHERE source_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if bad, err := reader.Summary(ctx); err == nil || strings.Contains(err.Error(), "private/secret") || bad.Sources != 0 {
		t.Fatalf("unsafe metadata exposed: %+v %v", bad, err)
	}
}

func TestOpenExistingWrongKeyAndV1NoMigration(t *testing.T) {
	s, o, _ := fixture(t)
	s.Close()
	key := filepath.Join(o.ConfigDir, "identity.key")
	if err := os.WriteFile(key, []byte(strings.Repeat("x", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExisting(context.Background(), o); err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("wrong key: %v", err)
	}
	s, o, _ = fixture(t)
	downgradeToV1(t, s)
	s.Close()
	if _, err := OpenExisting(context.Background(), o); !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("v1: %v", err)
	}
	db, err := sql.Open("sqlite", o.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("migrated v1: %d %v", version, err)
	}
}

func TestSharedTurnEvidenceReplacementAndOrdering(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "end-first", true: "start-first"}[reverse], func(t *testing.T) {
			s, opts, aID := fixture(t)
			ctx := context.Background()
			bID, _ := s.SourceID("hermes", "jsonl", filepath.Join(opts.ConfigDir, "second"))
			start := batch(bID)
			start.Turns[0].StartedMS = ptr(300)
			start.Turns[0].Status = "active"
			start.Observations[0].Kind = "turn_start"
			start.Observations[0].TimestampMS = 300
			start.Usage = nil
			end := batch(aID)
			end.Turns[0].StartedMS = nil
			end.Turns[0].EndedMS = ptr(200)
			end.Turns[0].Status = "completed"
			end.Observations[0].Kind = "turn_completed"
			end.Observations[0].TimestampMS = 200
			end.Usage = nil
			end.Observations[0].ID = strings.Repeat("1", 64)
			order := []Batch{end, start}
			if reverse {
				order = []Batch{start, end}
			}
			for _, b := range order {
				if err := s.Apply(ctx, b); err != nil {
					t.Fatal(err)
				}
			}
			check := func(status string, started, ended int64) {
				t.Helper()
				var got string
				var x, y sql.NullInt64
				if err := s.db.QueryRow(`SELECT status,started_ms,ended_ms FROM turns`).Scan(&got, &x, &y); err != nil || got != status || (started >= 0 && (!x.Valid || x.Int64 != started)) || (started < 0 && x.Valid) || (ended >= 0 && (!y.Valid || y.Int64 != ended)) || (ended < 0 && y.Valid) {
					t.Fatalf("turn %s %v %v, want %s %d %d: %v", got, x, y, status, started, ended, err)
				}
			}
			check("conflicting", 300, 200)
			old, _, _ := s.Cursor(ctx, aID)
			replace := Batch{Source: Source{ID: aID, Harness: "hermes", Type: "jsonl", CursorState: old}, Expected: &old, Replace: true, Outcome: ScanOutcome{Status: "complete"}}
			replace.Source.Generation++
			replace.Source.Status = "complete"
			if err := s.Apply(ctx, replace); err != nil {
				t.Fatal(err)
			}
			check("active", 300, -1)
			if got := counts(t, s); got[2] != 1 || got[3] != 1 {
				t.Fatalf("unrelated evidence lost: %v", got)
			}
		})
	}
}

func TestExistingWritableEnforcesForeignKeys(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenExistingWritable(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	b := batch(id)
	b.Sessions, b.Turns, b.Usage = nil, nil, nil
	if err := reopened.Apply(ctx, b); err == nil {
		t.Fatal("orphan observation accepted")
	}
	if got := counts(t, reopened); got[0] != 0 || got[3] != 0 {
		t.Fatalf("partial orphan write: %v", got)
	}
}

func TestSharedSessionEvidenceReplacementAndOrdering(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "end-first", true: "start-first"}[reverse], func(t *testing.T) {
			s, opts, aID := fixture(t)
			ctx := context.Background()
			bID, _ := s.SourceID("hermes", "jsonl", filepath.Join(opts.ConfigDir, "second"))
			end := batch(aID)
			end.Turns, end.Observations, end.Usage = nil, nil, nil
			end.Sessions[0].StartedMS = nil
			end.Sessions[0].EndedMS = ptr(200)
			end.Sessions[0].Status = "completed"
			start := batch(bID)
			start.Turns, start.Observations, start.Usage = nil, nil, nil
			start.Sessions[0].StartedMS = ptr(100)
			start.Sessions[0].Status = "active"
			order := []Batch{end, start}
			if reverse {
				order = []Batch{start, end}
			}
			for i, b := range order {
				if err := s.Apply(ctx, b); err != nil {
					t.Fatal(err)
				}
				if i == 0 && !reverse {
					var started sql.NullInt64
					if err := s.db.QueryRow(`SELECT started_ms FROM sessions`).Scan(&started); err != nil || started.Valid {
						t.Fatalf("invented start from end-only evidence: %v %v", started, err)
					}
				}
			}
			check := func(want string, hasStart, hasEnd bool) {
				t.Helper()
				var status string
				var x, y sql.NullInt64
				if err := s.db.QueryRow(`SELECT status,started_ms,ended_ms FROM sessions`).Scan(&status, &x, &y); err != nil || status != want || x.Valid != hasStart || y.Valid != hasEnd || (x.Valid && x.Int64 != 100) || (y.Valid && y.Int64 != 200) {
					t.Fatalf("session %q %v %v: %v", status, x, y, err)
				}
			}
			check("completed", true, true)
			old, _, _ := s.Cursor(ctx, aID)
			replace := Batch{Source: Source{ID: aID, Harness: "hermes", Type: "jsonl", CursorState: old}, Expected: &old, Replace: true, Outcome: ScanOutcome{Status: "complete"}}
			replace.Source.Generation++
			if err := s.Apply(ctx, replace); err != nil {
				t.Fatal(err)
			}
			check("active", true, false)
		})
	}
}

// Simulate an initialized v4 database: only the v5 staging tables are absent.
func downgradeToV4(t *testing.T, s *Store) {
	t.Helper()
	dropV6Indexes(t, s)
	for _, table := range []string{"stage_usage", "stage_observations", "stage_turns", "stage_sessions", "stage_revisions", "replacement_stages"} {
		if _, err := s.db.Exec(`DROP TABLE ` + table); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`PRAGMA user_version=4`); err != nil {
		t.Fatal(err)
	}
}

func TestV4MigrationPreservesHistoryAndStages(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	downgradeToV4(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("v4 read: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version int
	if err := reopened.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("version %d: %v", version, err)
	}
	if got, ok, err := reopened.Cursor(ctx, id); err != nil || !ok || got != old {
		t.Fatalf("cursor changed: %+v %v", got, err)
	}
	if got := counts(t, reopened); got[0] != 1 || got[1] != 1 || got[2] != 1 || got[3] != 1 || got[4] != 1 || got[5] != 1 {
		t.Fatalf("v4 history lost: %v", got)
	}
	var observation, usage string
	if err := reopened.db.QueryRow(`SELECT id FROM observations`).Scan(&observation); err != nil || observation != a.Observations[0].ID {
		t.Fatalf("observation: %q %v", observation, err)
	}
	if err := reopened.db.QueryRow(`SELECT id FROM usage_events`).Scan(&usage); err != nil || usage != a.Usage[0].ID {
		t.Fatalf("usage: %q %v", usage, err)
	}
	next := Batch{Source: a.Source, Outcome: ScanOutcome{Status: "complete"}}
	next.Source.Generation++
	if err := reopened.RestartStage(ctx, StageBatch{Base: old, Batch: next, EOF: true}); err != nil {
		t.Fatalf("stage after migration: %v", err)
	}
	stage, ok, err := reopened.Stage(ctx, id)
	if err != nil || !ok {
		t.Fatalf("stage after migration: %v %v", ok, err)
	}
	if err := reopened.DiscardStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	if got := counts(t, reopened); got[3] != 1 || got[4] != 1 {
		t.Fatalf("staging changed live history: %v", got)
	}
}

func TestV4MigrationFailureRollsBack(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	if err := s.Apply(ctx, batch(id)); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	downgradeToV4(t, s)
	// Key verification fails after the v5 DDL; its tables must roll back.
	if _, err := s.db.Exec(`UPDATE key_verifier SET verifier=? WHERE id=1`, strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(ctx, opts); err == nil {
		reopened.Close()
		t.Fatal("migration unexpectedly succeeded")
	}
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, tables int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 4 {
		t.Fatalf("failed migration version %d: %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='replacement_stages'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("partial stage table: %d %v", tables, err)
	}
	var cursor CursorState
	if err := db.QueryRow(`SELECT generation,offset,fingerprint,status,source_size,source_identity FROM sources WHERE source_id=?`, id).Scan(&cursor.Generation, &cursor.Offset, &cursor.Fingerprint, &cursor.Status, &cursor.SourceSize, &cursor.SourceIdentity); err != nil || cursor != old {
		t.Fatalf("rollback lost cursor: %+v %v", cursor, err)
	}
	var observations int
	if err := db.QueryRow(`SELECT count(*) FROM observations WHERE source_id=?`, id).Scan(&observations); err != nil || observations != 1 {
		t.Fatalf("rollback lost history: %d %v", observations, err)
	}
}

func TestV3SessionMigrationKeepsHistoryWithoutClaimingSharedLifecycle(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	a.Sessions[0].EndedMS = ptr(300)
	a.Sessions[0].Status = "completed"
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	dropV6Indexes(t, s)
	for _, q := range []string{`ALTER TABLE source_sessions DROP COLUMN started_ms`, `ALTER TABLE source_sessions DROP COLUMN ended_ms`, `ALTER TABLE source_sessions DROP COLUMN status`, `UPDATE sessions SET started_ms=100,ended_ms=300,status='completed'`, `PRAGMA user_version=3`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("v3 reader: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, exists, err := reopened.Cursor(ctx, id)
	if err != nil || !exists || got != old {
		t.Fatalf("cursor lost: %+v %v", got, err)
	}
	var x, y sql.NullInt64
	var status string
	if err := reopened.db.QueryRow(`SELECT started_ms,ended_ms,status FROM sessions`).Scan(&x, &y, &status); err != nil || x.Valid || y.Valid || status != "unknown" {
		t.Fatalf("legacy lifecycle attributed: %v %v %q: %v", x, y, status, err)
	}
	if got := counts(t, reopened); got[0] != 1 || got[1] != 1 || got[2] != 1 || got[3] != 1 || got[4] != 1 {
		t.Fatalf("history lost: %v", got)
	}
}

func TestV3SessionMigrationFailureRollsBack(t *testing.T) {
	s, opts, id := fixture(t)
	if err := s.Apply(context.Background(), batch(id)); err != nil {
		t.Fatal(err)
	}
	dropV6Indexes(t, s)
	for _, q := range []string{`ALTER TABLE source_sessions DROP COLUMN started_ms`, `ALTER TABLE source_sessions DROP COLUMN ended_ms`, `ALTER TABLE source_sessions DROP COLUMN status`, `PRAGMA user_version=3`, `CREATE TRIGGER reject_v4 BEFORE UPDATE ON sessions BEGIN SELECT RAISE(FAIL,'synthetic'); END`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(context.Background(), opts); err == nil {
		reopened.Close()
		t.Fatal("migration unexpectedly succeeded")
	}
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, columns int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("failed migration version %d: %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('source_sessions') WHERE name='started_ms'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("partial migration columns %d: %v", columns, err)
	}
}

func TestSharedSessionConflictsAndEqualEvidence(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, variant := range []string{"equal", "different-end", "different-status"} {
			s, opts, id := fixture(t)
			ctx := context.Background()
			other, _ := s.SourceID("hermes", "jsonl", filepath.Join(opts.ConfigDir, "other"))
			a, b := batch(id), batch(other)
			a.Turns, a.Observations, a.Usage = nil, nil, nil
			b.Turns, b.Observations, b.Usage = nil, nil, nil
			a.Sessions[0].EndedMS, b.Sessions[0].EndedMS = ptr(300), ptr(300)
			a.Sessions[0].Status, b.Sessions[0].Status = "completed", "completed"
			if variant == "different-end" {
				b.Sessions[0].EndedMS = ptr(301)
			}
			if variant == "different-status" {
				b.Sessions[0].Status = "aborted"
			}
			order := []Batch{a, b}
			if reverse {
				order = []Batch{b, a}
			}
			for _, item := range order {
				if err := s.Apply(ctx, item); err != nil {
					t.Fatal(err)
				}
			}
			var status string
			if err := s.db.QueryRow(`SELECT status FROM sessions`).Scan(&status); err != nil {
				t.Fatal(err)
			}
			want := "completed"
			if variant != "equal" {
				want = "conflicting"
			}
			if status != want {
				t.Fatalf("reverse=%v variant=%s status=%q", reverse, variant, status)
			}
		}
	}
}

func TestEqualTurnEndSubtypeConflictBothOrders(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		s, opts, id := fixture(t)
		ctx := context.Background()
		other, _ := s.SourceID("hermes", "jsonl", filepath.Join(opts.ConfigDir, "other"))
		a, b := batch(id), batch(other)
		a.Usage, b.Usage = nil, nil
		a.Turns[0].EndedMS, b.Turns[0].EndedMS = ptr(300), ptr(300)
		a.Turns[0].Status, b.Turns[0].Status = "completed", "aborted"
		a.Observations[0].Kind, b.Observations[0].Kind = "turn_completed", "turn_aborted"
		a.Observations[0].TimestampMS, b.Observations[0].TimestampMS = 300, 300
		b.Observations[0].ID = strings.Repeat("1", 64)
		order := []Batch{a, b}
		if reverse {
			order = []Batch{b, a}
		}
		for _, item := range order {
			if err := s.Apply(ctx, item); err != nil {
				t.Fatal(err)
			}
		}
		var status string
		if err := s.db.QueryRow(`SELECT status FROM turns`).Scan(&status); err != nil || status != "conflicting" {
			t.Fatalf("reverse=%v status=%q err=%v", reverse, status, err)
		}
	}
}

func downgradeToV2(t *testing.T, s *Store) {
	t.Helper()
	dropV6Indexes(t, s)
	for _, q := range []string{`ALTER TABLE source_sessions DROP COLUMN started_ms`, `ALTER TABLE source_sessions DROP COLUMN ended_ms`, `ALTER TABLE source_sessions DROP COLUMN status`, `ALTER TABLE source_turns DROP COLUMN started_ms`, `ALTER TABLE source_turns DROP COLUMN ended_ms`, `ALTER TABLE source_turns DROP COLUMN status`, `PRAGMA user_version=2`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestV2MigrationPreservesRowsWithoutInventingSubtype(t *testing.T) {
	s, opts, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	a.Turns[0].EndedMS = ptr(500)
	a.Turns[0].Status = "completed"
	a.Observations[0].Kind = "turn_end"
	a.Observations[0].TimestampMS = 500
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	downgradeToV2(t, s)
	if _, err := s.db.Exec(`UPDATE turns SET started_ms=100,ended_ms=500,status='completed'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenExisting(ctx, opts); !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("v2 reader: %v", err)
	}
	reopened, err := Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, ok, err := reopened.Cursor(ctx, id)
	if err != nil || !ok || got != old {
		t.Fatalf("cursor lost: %+v %v", got, err)
	}
	var start, end sql.NullInt64
	var status string
	if err := reopened.db.QueryRow(`SELECT started_ms,ended_ms,status FROM turns WHERE id=?`, a.Turns[0].ID).Scan(&start, &end, &status); err != nil || start.Valid || !end.Valid || end.Int64 != 500 || status != "unknown" {
		t.Fatalf("legacy lifecycle attributed: %v %v %q %v", start, end, status, err)
	}
	if got := counts(t, reopened); got[0] != 1 || got[2] != 1 || got[3] != 1 || got[4] != 1 {
		t.Fatalf("migration lost rows: %v", got)
	}
	var scope, usageID string
	if err := reopened.db.QueryRow(`SELECT id,scope_id FROM usage_events`).Scan(&usageID, &scope); err != nil || usageID != a.Usage[0].ID || scope != a.Usage[0].ScopeID {
		t.Fatalf("usage lost: %q %q %v", usageID, scope, err)
	}
}

func TestV2MigrationFailureRollsBack(t *testing.T) {
	s, opts, id := fixture(t)
	if err := s.Apply(context.Background(), batch(id)); err != nil {
		t.Fatal(err)
	}
	downgradeToV2(t, s)
	if _, err := s.db.Exec(`CREATE TRIGGER reject_v3 BEFORE UPDATE ON turns BEGIN SELECT RAISE(FAIL,'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if other, err := Open(context.Background(), opts); err == nil {
		other.Close()
		t.Fatal("migration unexpectedly succeeded")
	}
	db, err := sql.Open("sqlite", opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, columns int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("version %d %v", version, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('source_turns') WHERE name='started_ms'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("partial migration %d %v", columns, err)
	}
}

func TestRepeatedAndContradictoryTurnBoundaries(t *testing.T) {
	s, _, id := fixture(t)
	ctx := context.Background()
	a := batch(id)
	a.Usage = nil
	a.Observations[0].Kind = "turn_start"
	a.Observations[0].TimestampMS = 100
	if err := s.Apply(ctx, a); err != nil {
		t.Fatal(err)
	}
	old, _, _ := s.Cursor(ctx, id)
	repeated := Batch{Source: a.Source, Expected: &old, Outcome: a.Outcome,
		Observations: []Observation{{ID: strings.Repeat("1", 64), SessionID: a.Sessions[0].ID, TurnID: a.Turns[0].ID, Kind: "turn_start", TimestampMS: 100}}}
	repeated.Source.Offset++
	if err := s.Apply(ctx, repeated); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM turns`).Scan(&status); err != nil || status != "active" {
		t.Fatalf("repeat: %q %v", status, err)
	}
	old, _, _ = s.Cursor(ctx, id)
	contradiction := repeated
	contradiction.Expected = &old
	contradiction.Source.Offset++
	contradiction.Observations = []Observation{{ID: strings.Repeat("2", 64), SessionID: a.Sessions[0].ID, TurnID: a.Turns[0].ID, Kind: "turn_start", TimestampMS: 101}}
	if err := s.Apply(ctx, contradiction); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT status FROM turns`).Scan(&status); err != nil || status != "conflicting" {
		t.Fatalf("contradiction: %q %v", status, err)
	}
	failed := contradiction
	failed.Expected = &old // Stale CAS must not remove conflicting evidence.
	failed.Replace = true
	failed.Source.Generation++
	failed.Observations = nil
	if err := s.Apply(ctx, failed); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale replacement: %v", err)
	}
	if err := s.db.QueryRow(`SELECT status FROM turns`).Scan(&status); err != nil || status != "conflicting" {
		t.Fatalf("rollback: %q %v", status, err)
	}
}
