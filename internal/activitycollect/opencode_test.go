package activitycollect

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

func openCodeFixture(t *testing.T) (*activitystore.Store, *sql.DB, ai.LocalActivitySource) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	s, err := activitystore.Open(context.Background(), activitystore.Options{ConfigDir: filepath.Join(dir, "config"), DBPath: filepath.Join(dir, "activity.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	path := filepath.Join(dir, "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err = db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE session(id TEXT,directory TEXT); CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT); INSERT INTO session VALUES('private-session','/private/project');`); err != nil {
		t.Fatal(err)
	}
	return s, db, ai.LocalActivitySource{Harness: "opencode", Type: "sqlite", Path: path}
}
func openCodeInsert(t *testing.T, db *sql.DB, id string, seq int, data string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO session_message VALUES(?,?,?,?,?,?)`, id, "private-session", "assistant", seq, int64(1795600000000)+int64(seq), data); err != nil {
		t.Fatal(err)
	}
}
func openCodeCursor(t *testing.T, s *activitystore.Store, src ai.LocalActivitySource) activitystore.CursorState {
	t.Helper()
	id, err := s.SourceID(src.Harness, src.Type, src.Path)
	if err != nil {
		t.Fatal(err)
	}
	c, ok, err := s.Cursor(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("cursor: %v %v", ok, err)
	}
	return c
}
func openCodeRows(t *testing.T, dbPath string) (string, int64) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var id string
	var input int64
	if err := db.QueryRow(`SELECT id,input_tokens FROM usage_events`).Scan(&id, &input); err != nil {
		t.Fatal(err)
	}
	return id, input
}
func TestOpenCodeReconcileMissingValidatesTypesAndRetainsHistory(t *testing.T) {
	s, db, src := openCodeFixture(t)
	openCodeInsert(t, db, "private-message", 1, `{"role":"assistant","tokens":{"input":4}}`)
	ctx := context.Background()
	if _, err := CollectOpenCode(ctx, s, src); err != nil {
		t.Fatal(err)
	}
	id, err := s.SourceID(src.Harness, src.Type, src.Path)
	if err != nil {
		t.Fatal(err)
	}
	old, ok, err := s.Cursor(ctx, id)
	if err != nil || !ok {
		t.Fatal(err)
	}
	for _, invalid := range []ai.LocalActivitySource{{Harness: "opencode", Type: "jsonl", Path: src.Path}, {Harness: "codex", Type: "sqlite", Path: src.Path}} {
		if _, err := ReconcileMissing(ctx, s, "opencode", []ai.LocalActivitySource{invalid}); err == nil {
			t.Fatal("invalid harness/type pair accepted")
		}
	}
	if out, err := ReconcileMissing(ctx, s, "hermes", nil); err != nil || out.Missing != 0 {
		t.Fatalf("Hermes reconciliation changed an unrelated source: %+v %v", out, err)
	}
	if out, err := ReconcileMissing(ctx, s, "opencode", []ai.LocalActivitySource{src}); err != nil || out.Missing != 0 {
		t.Fatalf("present source: %+v %v", out, err)
	}
	if out, err := ReconcileMissing(ctx, s, "opencode", nil); err != nil || out.Missing != 1 {
		t.Fatalf("missing source: %+v %v", out, err)
	}
	missing, ok, err := s.Cursor(ctx, id)
	if err != nil || !ok || missing.Status != "missing" || missing.Generation != old.Generation || missing.Fingerprint != old.Fingerprint || missing.SourceIdentity != old.SourceIdentity || missing.SourceSize != old.SourceSize {
		t.Fatalf("lost cursor: %+v %v", missing, err)
	}
	if total := summary(t, s); total.Observations != 1 || total.UsageEvents != 1 || total.Outcomes[0].Status != "missing" {
		t.Fatalf("lost published rows: %+v", total)
	}
	if out, err := ReconcileMissing(ctx, s, "opencode", nil); err != nil || out.Missing != 0 {
		t.Fatalf("missing idempotence: %+v %v", out, err)
	}
	if out, err := CollectOpenCode(ctx, s, src); err != nil || out.Status != "complete" || out.Observations != 0 || summary(t, s).Observations != 1 {
		t.Fatalf("reappearance: %+v %v", out, err)
	}
}

func TestOpenCodePhysicalIdentityIsKeyedAcrossReopenAndReplacement(t *testing.T) {
	s, db, src := openCodeFixture(t)
	openCodeInsert(t, db, "private-message", 1, `{"role":"assistant","tokens":{"input":4}}`)
	ctx := context.Background()
	read, err := ai.ReadLocalOpenCodeSQLite(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CollectOpenCode(ctx, s, src); err != nil {
		t.Fatal(err)
	}
	initial := openCodeCursor(t, s, src)
	if initial.SourceIdentity == read.Cursor.SourceID || initial.SourceIdentity != s.ScopedID("opencode-physical-main-file", read.Cursor.SourceID) {
		t.Fatal("physical identity was not keyed before persistence")
	}
	root := filepath.Dir(src.Path)
	reopened, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: filepath.Join(root, "config"), DBPath: filepath.Join(root, "activity.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if cursor := openCodeCursor(t, reopened, src); cursor.SourceIdentity != initial.SourceIdentity {
		t.Fatal("physical identity changed across store reopen")
	}
	if out, err := CollectOpenCode(ctx, reopened, src); err != nil || out.Observations != 0 || openCodeCursor(t, reopened, src).Generation != initial.Generation {
		t.Fatalf("same file after reopen: %+v %v", out, err)
	}
	replacementDigest := strings.Repeat("b", 64)
	replacement := func(context.Context, ai.LocalActivitySource) (ai.LocalActivityRead, error) {
		return ai.LocalActivityRead{Reset: true, Cursor: ai.ClockoliJSONLCursor{SourceID: replacementDigest, SourceSize: read.Cursor.SourceSize}, Records: read.Records}, nil
	}
	if _, err := collectOpenCodeWithHooks(ctx, reopened, src, replacement, nil); err != nil {
		t.Fatal(err)
	}
	next := openCodeCursor(t, reopened, src)
	if next.SourceIdentity == initial.SourceIdentity || next.SourceIdentity == replacementDigest || next.SourceIdentity != reopened.ScopedID("opencode-physical-main-file", replacementDigest) || next.Generation != initial.Generation+1 {
		t.Fatal("same-path replacement did not persist its keyed physical identity")
	}
}
func TestOpenCodeFullReplacementLateWALAndStableKeys(t *testing.T) {
	s, db, src := openCodeFixture(t)
	openCodeInsert(t, db, "private-message", 1, `{"role":"assistant","tokens":{"input":4,"output":2,"cache":{"read":1,"write":3}}}`)
	first, err := CollectOpenCode(context.Background(), s, src)
	if err != nil || first.Status != "complete" || first.Observations != 1 || first.UsageEvents != 1 {
		t.Fatalf("first %+v %v", first, err)
	}
	prior := openCodeCursor(t, s, src)
	if prior.Offset != 0 || prior.SourceIdentity == "" || prior.Fingerprint == "" || prior.SourceSize <= 0 {
		t.Fatalf("not a full snapshot cursor: %+v", prior)
	}
	rowID, _ := openCodeRows(t, filepath.Join(filepath.Dir(src.Path), "activity.db"))
	if again, err := CollectOpenCode(context.Background(), s, src); err != nil || again.Observations != 0 || again.UsageEvents != 0 || openCodeCursor(t, s, src).Generation != prior.Generation {
		t.Fatalf("duplicate: %+v %v", again, err)
	}
	// A late message ordered before the first one shifts snapshot ordinals,
	// but must not change the original message's HMAC identity.
	if _, err := db.Exec(`INSERT INTO session_message VALUES(?,?,?,?,?,?)`, "private-earlier", "private-session", "user", 0, int64(1795599999999), `{"role":"user"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := CollectOpenCode(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	shiftedID, _ := openCodeRows(t, filepath.Join(filepath.Dir(src.Path), "activity.db"))
	if shiftedID != rowID {
		t.Fatal("ordinal shift changed message identity")
	}
	openCodeInsert(t, db, "private-late", 2, `{"role":"assistant","tokens":{"input":9}}`)
	later, err := CollectOpenCode(context.Background(), s, src)
	if err != nil || later.Observations != 3 || later.UsageEvents != 2 || summary(t, s).UsageEvents != 2 || openCodeCursor(t, s, src).Generation <= prior.Generation {
		t.Fatalf("late WAL: %+v %v", later, err)
	}
	if _, err := db.Exec(`DELETE FROM session_message WHERE id='private-late'; UPDATE session_message SET data='{"role":"assistant","tokens":{"input":7}}' WHERE id='private-message'`); err != nil {
		t.Fatal(err)
	}
	replaced, err := CollectOpenCode(context.Background(), s, src)
	newID, input := openCodeRows(t, filepath.Join(filepath.Dir(src.Path), "activity.db"))
	if err != nil || replaced.Observations != 2 || replaced.UsageEvents != 1 || summary(t, s).Observations != 2 || summary(t, s).UsageEvents != 1 || rowID != newID || input != 7 {
		t.Fatalf("replacement: %+v %v ids %v input %d", replaced, err, rowID == newID, input)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(src.Path), "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-session", "private-message", "private-late", "/private/project", src.Path} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("sensitive source metadata persisted")
		}
	}
}
func TestOpenCodeWindowPreservesPriorUnboundedHistory(t *testing.T) {
	s, db, src := openCodeFixture(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO session_message VALUES('old','private-session','assistant',0,1790000000000,'{"role":"assistant","tokens":{"input":3}}')`); err != nil {
		t.Fatal(err)
	}
	openCodeInsert(t, db, "recent", 1, `{"role":"assistant","tokens":{"input":4}}`)
	if out, err := CollectOpenCode(ctx, s, src); err != nil || out.Observations != 2 || out.UsageEvents != 2 {
		t.Fatalf("unbounded baseline: %+v %v", out, err)
	}
	prior := openCodeCursor(t, s, src)
	start, end := time.UnixMilli(1795500000000).UTC(), time.UnixMilli(1795700000000).UTC()
	assertWindow := func(n int) {
		t.Helper()
		out, e := CollectOpenCodeDateRange(ctx, s, src, start, end)
		cursor := openCodeCursor(t, s, src)
		total := summary(t, s)
		if e != nil || out.Status != "complete" || cursor.Generation <= prior.Generation || total.Observations != int64(n) || total.UsageEvents != int64(n) || total.Partial {
			t.Fatalf("window reconciliation: %+v %v total=%+v", out, e, total)
		}
		prior = cursor
	}
	assertWindow(2)
	if _, err := db.Exec(`UPDATE session_message SET data='{"role":"assistant","tokens":{"input":8}}' WHERE id='recent'`); err != nil {
		t.Fatal(err)
	}
	assertWindow(2)
	if _, err := db.Exec(`DELETE FROM session_message WHERE id='recent'`); err != nil {
		t.Fatal(err)
	}
	assertWindow(1)
	if out, err := CollectOpenCode(ctx, s, src); err != nil || out.Status != "complete" || summary(t, s).Observations != 1 || summary(t, s).UsageEvents != 1 {
		t.Fatalf("unbounded recovery: %+v %v", out, err)
	}
}

func TestOpenCodeFirstWindowDoesNotImportOldHistory(t *testing.T) {
	s, db, src := openCodeFixture(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO session_message VALUES('old','private-session','assistant',0,1790000000000,'{"role":"assistant","tokens":{"input":3}}')`); err != nil {
		t.Fatal(err)
	}
	openCodeInsert(t, db, "recent", 1, `{"role":"assistant","tokens":{"input":4}}`)
	start, end := time.UnixMilli(1795500000000).UTC(), time.UnixMilli(1795700000000).UTC()
	if out, err := CollectOpenCodeDateRange(ctx, s, src, start, end); err != nil || out.Status != "complete" || out.Observations != 1 || out.UsageEvents != 1 || summary(t, s).Observations != 1 || summary(t, s).UsageEvents != 1 {
		t.Fatalf("initial window: %+v %v", out, err)
	}
	prior := openCodeCursor(t, s, src)
	if out, err := CollectOpenCodeDateRange(ctx, s, src, start, end); err != nil || out.Status != "complete" || out.Observations != 0 || openCodeCursor(t, s, src).Generation != prior.Generation {
		t.Fatalf("unchanged window: %+v %v", out, err)
	}
	openCodeInsert(t, db, "later", 2, `{"role":"assistant","tokens":{"input":5}}`)
	if out, err := CollectOpenCodeDateRange(ctx, s, src, start, end); err != nil || out.Status != "complete" || summary(t, s).Observations != 2 || summary(t, s).UsageEvents != 2 || openCodeCursor(t, s, src).Fingerprint == prior.Fingerprint {
		t.Fatalf("new eligible evidence must be collected: %+v %v", out, err)
	}
}

func TestOpenCodeFailureRetainsHistoryAndFirstSourceUnavailable(t *testing.T) {
	s, db, src := openCodeFixture(t)
	openCodeInsert(t, db, "private-message", 1, `{"role":"assistant","tokens":{"input":4}}`)
	if _, err := CollectOpenCode(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	before := openCodeCursor(t, s, src)
	if _, err := db.Exec(`INSERT INTO session_message VALUES('bad','private-session','assistant',2,1795600000002,'not json')`); err != nil {
		t.Fatal(err)
	}
	failed, err := CollectOpenCode(context.Background(), s, src)
	after := openCodeCursor(t, s, src)
	if err == nil || failed.Status != "partial" || failed.ErrorCode != "io" || after.Generation != before.Generation || after.Fingerprint != before.Fingerprint || after.SourceIdentity != before.SourceIdentity || after.Offset != before.Offset || summary(t, s).UsageEvents != 1 || !summary(t, s).Partial {
		t.Fatalf("failure: %+v %v before %+v after %+v", failed, err, before, after)
	}
	if strings.Contains(err.Error(), src.Path) || strings.Contains(err.Error(), "private-message") {
		t.Fatal("error leaked native data")
	}
	missing := src
	missing.Path += "-missing"
	out, err := CollectOpenCode(context.Background(), s, missing)
	if err == nil || out.Status != "unavailable" || summary(t, s).Sources != 1 {
		t.Fatalf("first missing: %+v %v", out, err)
	}
	if _, err := db.Exec(`DELETE FROM session_message WHERE id='bad'`); err != nil {
		t.Fatal(err)
	}
	repaired, err := CollectOpenCode(context.Background(), s, src)
	if err != nil || repaired.Status != "complete" || repaired.UsageEvents != 0 || openCodeCursor(t, s, src).Generation != before.Generation || summary(t, s).UsageEvents != 1 {
		t.Fatalf("repair: %+v %v", repaired, err)
	}
}
func TestOpenCodeCASRetryAndDiscardFailedCandidate(t *testing.T) {
	s, _, src := openCodeFixture(t)
	calls := 0
	record := ai.LocalActivityRecord{SessionID: "private-session", NativeKey: "private-message", Kind: "message", Role: "assistant", Timestamp: time.UnixMilli(1795600000001), Offset: 1, Usage: &ai.LocalActivityUsage{Semantics: "delta"}}
	reader := func(context.Context, ai.LocalActivitySource) (ai.LocalActivityRead, error) {
		calls++
		return ai.LocalActivityRead{Reset: true, Records: []ai.LocalActivityRecord{record}, Cursor: ai.ClockoliJSONLCursor{SourceID: strings.Repeat("a", 64), SourceSize: 32}}, nil
	}
	triggered := false
	out, err := collectOpenCodeWithHooks(context.Background(), s, src, reader, func() {
		if !triggered {
			triggered = true
			if _, e := collectOpenCodeWithHooks(context.Background(), s, src, reader, nil); e != nil {
				t.Fatal(e)
			}
		}
	})
	if err != nil || out.Status != "complete" || calls < 3 || summary(t, s).Observations != 1 {
		t.Fatalf("CAS: %+v %v calls %d", out, err, calls)
	}
	before := openCodeCursor(t, s, src)
	badReader := func(context.Context, ai.LocalActivitySource) (ai.LocalActivityRead, error) {
		return ai.LocalActivityRead{Reset: true, Records: []ai.LocalActivityRecord{record}, Cursor: ai.ClockoliJSONLCursor{SourceID: strings.Repeat("b", 64)}}, errors.New("/private/source private-message")
	}
	failed, err := collectOpenCodeWithHooks(context.Background(), s, src, badReader, nil)
	if err == nil || strings.Contains(err.Error(), "private") || failed.Observations != 0 || failed.Status != "partial" || openCodeCursor(t, s, src).SourceIdentity != before.SourceIdentity || summary(t, s).Observations != 1 {
		t.Fatalf("failed candidate: %+v %v", failed, err)
	}
}
func TestOpenCodeSamePathReplacementAndSharedParent(t *testing.T) {
	s, db, src := openCodeFixture(t)
	openCodeInsert(t, db, "private-message", 1, `{"role":"assistant","tokens":{"input":1}}`)
	if _, err := CollectOpenCode(context.Background(), s, src); err != nil {
		t.Fatal(err)
	}
	old := openCodeCursor(t, s, src)
	other := src
	other.Path += "-other"
	synthetic := func(context.Context, ai.LocalActivitySource) (ai.LocalActivityRead, error) {
		return ai.LocalActivityRead{Reset: true, Cursor: ai.ClockoliJSONLCursor{SourceID: strings.Repeat("b", 64), SourceSize: 21}, Records: []ai.LocalActivityRecord{{SessionID: "private-session", NativeKey: "other-message", Kind: "message", Role: "user", Offset: 1, Timestamp: time.UnixMilli(1795600000000)}}}, nil
	}
	if _, err := collectOpenCodeWithHooks(context.Background(), s, other, synthetic, nil); err != nil {
		t.Fatal(err)
	}
	// A different physical main file at the same path changes SourceIdentity,
	// while shared session evidence from another source remains associated.
	replacement := func(context.Context, ai.LocalActivitySource) (ai.LocalActivityRead, error) {
		return ai.LocalActivityRead{Reset: true, Cursor: ai.ClockoliJSONLCursor{SourceID: strings.Repeat("c", 64), SourceSize: 22}}, nil
	}
	out, err := collectOpenCodeWithHooks(context.Background(), s, src, replacement, nil)
	now := openCodeCursor(t, s, src)
	if err != nil || out.Status != "complete" || now.SourceIdentity == old.SourceIdentity || now.Generation != old.Generation+1 || summary(t, s).Sessions != 1 || summary(t, s).Observations != 1 || summary(t, s).UsageEvents != 0 {
		t.Fatalf("same path replacement: %+v %v cursor %+v summary %+v", out, err, now, summary(t, s))
	}
}

func TestOpenCodeABAFailedReadAndFailedApplyPreservePublishedRows(t *testing.T) {
	s, _, src := openCodeFixture(t)
	ctx := context.Background()
	base := func(context.Context, ai.LocalActivitySource) (ai.LocalActivityRead, error) {
		return ai.LocalActivityRead{Reset: true, Cursor: ai.ClockoliJSONLCursor{SourceID: strings.Repeat("a", 64), SourceSize: 12}, Records: []ai.LocalActivityRecord{{SessionID: "private-session", NativeKey: "private-message", Kind: "message", Role: "user", Offset: 1, Timestamp: time.UnixMilli(1795600000000)}}}, nil
	}
	if _, err := collectOpenCodeWithHooks(ctx, s, src, base, nil); err != nil {
		t.Fatal(err)
	}
	old := openCodeCursor(t, s, src)
	// An A→B→A opening race rejected by the reader must not publish B's rows.
	failedReader := func(context.Context, ai.LocalActivitySource) (ai.LocalActivityRead, error) {
		return ai.LocalActivityRead{Reset: true, Cursor: ai.ClockoliJSONLCursor{SourceID: strings.Repeat("b", 64)}, Records: []ai.LocalActivityRecord{{SessionID: "private-session", NativeKey: "private-B", Kind: "message", Role: "user", Offset: 1, Timestamp: time.UnixMilli(1795600000001)}}}, errors.New("/private/path private-B")
	}
	if out, err := collectOpenCodeWithHooks(ctx, s, src, failedReader, nil); err == nil || out.Status != "partial" || strings.Contains(err.Error(), "private-B") {
		t.Fatalf("failed ABA: %+v %v", out, err)
	}
	partial := openCodeCursor(t, s, src)
	if partial.Generation != old.Generation || partial.SourceIdentity != old.SourceIdentity || summary(t, s).Observations != 1 {
		t.Fatal("failed ABA published candidate")
	}
	if out, err := collectOpenCodeWithHooks(ctx, s, src, base, nil); err != nil || out.Status != "complete" || out.Observations != 0 || openCodeCursor(t, s, src).Generation != old.Generation {
		t.Fatalf("A restored: %+v %v", out, err)
	}

	// Foreign ownership of an observation must abort the whole replacement.
	other := src
	other.Path += "-foreign"
	sourceID, _ := s.SourceID(src.Harness, src.Type, src.Path)
	otherID, _ := s.SourceID(other.Harness, other.Type, other.Path)
	sid := s.ScopedID("session", "opencode", "private-session")
	key := s.ScopedID("opencode-message", sourceID, "private-session", "private-collision")
	foreignID := s.ScopedID("observation", sourceID, key)
	foreign := activitystore.Batch{Source: activitystore.Source{ID: otherID, Harness: "opencode", Type: "sqlite", CursorState: activitystore.CursorState{Generation: 1, Fingerprint: strings.Repeat("c", 64), Status: "complete", SourceIdentity: strings.Repeat("d", 64)}}, Sessions: []activitystore.Session{{ID: sid}}, Observations: []activitystore.Observation{{ID: foreignID, SessionID: sid, Kind: "message", Role: "user", TimestampMS: 1795600000001}}, Outcome: activitystore.ScanOutcome{Status: "complete"}}
	if err := s.Apply(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	newRead := func(context.Context, ai.LocalActivitySource) (ai.LocalActivityRead, error) {
		return ai.LocalActivityRead{Reset: true, Cursor: ai.ClockoliJSONLCursor{SourceID: strings.Repeat("b", 64), SourceSize: 20}, Records: []ai.LocalActivityRecord{{SessionID: "private-session", NativeKey: "private-collision", Kind: "message", Role: "user", Offset: 1, Timestamp: time.UnixMilli(1795600000001)}}}, nil
	}
	if out, err := collectOpenCodeWithHooks(ctx, s, src, newRead, nil); err == nil || out.Observations != 0 || out.UsageEvents != 0 || openCodeCursor(t, s, src) != old || summary(t, s).Observations != 2 {
		t.Fatalf("failed apply: %+v %v cursor %+v", out, err, openCodeCursor(t, s, src))
	}
}

func TestOpenCodeWindowPagesAndIgnoresToolBodies(t *testing.T) {
	store, db, src := openCodeFixture(t)
	ctx := context.Background()
	if _, e := db.Exec(`CREATE INDEX active ON session_message(time_created,session_id,seq,id);
    CREATE TABLE part(id TEXT, message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);
    CREATE INDEX part_message ON part(message_id);
    INSERT INTO session_message VALUES ('irrelevant','private-session','assistant',0,1000,'broken old record');
    WITH RECURSIVE v(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM v WHERE i<410)
    INSERT INTO session_message SELECT 'a'||i,'private-session','assistant',i,1795600000000+i,'{"tokens":{"input":4}}' FROM v;
    INSERT INTO session_message VALUES('tool','private-session','tool',411,1795600000411,zeroblob(5000000));
    INSERT INTO session_message VALUES('request','private-session','user',412,1795600000412,'{}');
    INSERT INTO part VALUES('large','request','private-session','{"type":"tool_result","body":"'||hex(zeroblob(600000))||'"}',1795600000412);
    INSERT INTO part VALUES('text','request','private-session','{"type":"text","text":"recent request"}',1795600000413)`); e != nil {
		t.Fatal(e)
	}
	start, end := time.UnixMilli(1795600000000).UTC(), time.UnixMilli(1795600000500).UTC()
	out, e := CollectOpenCodeDateRange(ctx, store, src, start, end)
	if e != nil || out.Observations != 411 || out.UsageEvents != 410 {
		t.Fatalf("scoped projection: %+v %v", out, e)
	}
	d, e := ai.ReadLocalOpenCodeWindow(ctx, src, start, end, true, nil)
	if e != nil || len(d.Text) != 1 || d.Text[ai.OpenCodeDirectUserKey{SessionID: "private-session", MessageID: "request", Ordinal: 411}] != "recent request" {
		t.Fatalf("direct text after large tool: %v", e)
	}
	pages := 0
	_, e = ai.ReadLocalOpenCodeWindow(ctx, src, start, end, false, func(page []ai.LocalActivityRecord) error {
		if len(page) > 200 {
			t.Fatal("page too large")
		}
		pages++
		if pages == 1 {
			openCodeInsert(t, db, "new", 413, "{}")
		}
		return nil
	})
	if e != nil || pages != 3 {
		t.Fatalf("concurrent WAL append: %d %v", pages, e)
	}
	out, e = CollectOpenCodeDateRange(ctx, store, src, start, end)
	if e != nil || out.Observations != 412 {
		t.Fatalf("next snapshot: %+v %v", out, e)
	}
}

func TestOpenCodeParentAcrossSQLiteWindow(t *testing.T) {
	s, db, src := openCodeFixture(t)
	if _, e := db.Exec(`INSERT INTO session_message VALUES('request','private-session','user',0,1795600000000,'{"role":"user"}')`); e != nil {
		t.Fatal(e)
	}
	openCodeInsert(t, db, "direct", 1, `{"parentID":"request","tokens":{"input":7}}`)
	openCodeInsert(t, db, "other", 2, `{"parentID":"another","tokens":{"input":11}}`)
	for i := 0; i < 2; i++ {
		if _, e := CollectOpenCodeDateRange(context.Background(), s, src, time.UnixMilli(1795500000000).UTC(), time.UnixMilli(1795700000000).UTC()); e != nil {
			t.Fatal(e)
		}
		assertMessageOwner(t, filepath.Join(filepath.Dir(src.Path), "activity.db"))
	}
}
