//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
)

type openCodeIdentityStub struct {
	identity sqlite.FileIdentity
	err      error
}

func (s openCodeIdentityStub) FileControlMainFileIdentity() (sqlite.FileIdentity, error) {
	return s.identity, s.err
}

func TestOpenCodeSQLiteOpenedIdentityFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		driver any
		held   string
		accept bool
	}{
		{"matching", openCodeIdentityStub{identity: sqlite.FileIdentity{Device: 42, File: 73}}, "42:73", true},
		{"absent-interface", struct{}{}, "42:73", false},
		{"unsupported", openCodeIdentityStub{err: sqlite.ErrUnsupportedMainFile}, "42:73", false},
		{"mismatch", openCodeIdentityStub{identity: sqlite.FileIdentity{Device: 42, File: 74}}, "42:73", false},
		{"empty-held-identity", openCodeIdentityStub{identity: sqlite.FileIdentity{Device: 42, File: 73}}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := openCodeSQLiteOpenedMainFileMatches(tc.driver, tc.held)
			if (err == nil) != tc.accept {
				t.Fatalf("identity acceptance: %v", err)
			}
		})
	}
}

func openCodeMetadataFixture(t *testing.T, schema string) (*sql.DB, LocalActivitySource) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private-source.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err = db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	return db, LocalActivitySource{Harness: "opencode", Type: "sqlite", Path: path}
}
func insertOpenCode(t *testing.T, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.Exec(statement, args...); err != nil {
		t.Fatal(err)
	}
}

const ocSession = `CREATE TABLE session(id TEXT,directory TEXT,version TEXT);`
const ocV1 = ocSession + `CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT);`
const ocV2 = ocSession + `CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT);`

func TestOpenCodeSQLiteFullReconciliationGenerationsAndPrivacy(t *testing.T) {
	for _, tc := range []struct{ name, schema, table string }{{"v1", ocV1, "message"}, {"v2", ocV2, "session_message"}, {"renamed", `CREATE TABLE session_v2(id TEXT,directory TEXT,version TEXT);CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT);`, "session_message"}} {
		t.Run(tc.name, func(t *testing.T) {
			db, source := openCodeMetadataFixture(t, tc.schema)
			st := "session"
			if tc.name == "renamed" {
				st = "session_v2"
			}
			insertOpenCode(t, db, "INSERT INTO "+st+" VALUES(?,?,?)", "ses_private", "/secret/root", "2")
			payload := `{"role":"assistant","tokens":{"input":10,"output":4,"reasoning":2,"cache":{"read":3,"write":5}},"text":"secret prompt","content":[{"state":{"input":"secret args"}}]}`
			if tc.table == "message" {
				insertOpenCode(t, db, `INSERT INTO message VALUES(?,?,?,?)`, "msg_first", "ses_private", 1795600000000, payload)
			} else {
				insertOpenCode(t, db, `INSERT INTO session_message VALUES(?,?,?,?,?,?)`, "msg_first", "ses_private", "assistant", 1, 1795600000000, payload)
			}
			got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
			if err != nil || got.Partial || !got.Reset || len(got.Records) != 1 {
				t.Fatalf("read: %+v %v", got, err)
			}
			if id, err := hex.DecodeString(got.Cursor.SourceID); err != nil || len(id) != sha256.Size || got.Cursor.SourceSize <= 0 || got.Cursor.Offset != 0 || got.Cursor.PrefixSHA256 != "" {
				t.Fatalf("invalid full-snapshot source metadata: %+v %v", got.Cursor, err)
			}
			r := got.Records[0]
			if r.Kind != "message" || r.Role != "assistant" || r.NativeKey != "msg_first" || r.SessionID != "ses_private" || r.Offset != 1 || r.Timestamp.UnixMilli() != 1795600000000 {
				t.Fatalf("record: %+v", r)
			}
			u := r.Usage
			if u == nil || u.Semantics != "delta" || u.Input == nil || *u.Input != 10 || u.CachedInput == nil || *u.CachedInput != 3 || u.CacheWrite == nil || *u.CacheWrite != 5 || u.Output == nil || *u.Output != 4 || u.Reasoning == nil || *u.Reasoning != 2 {
				t.Fatalf("usage: %+v", u)
			}
			b, _ := json.Marshal(struct {
				S LocalActivitySource
				R LocalActivityRead
			}{source, got})
			for _, secret := range []string{"ses_private", "msg_first", source.Path, "/secret/root", "secret prompt", "secret args", got.Cursor.SourceID} {
				if strings.Contains(string(b), secret) {
					t.Fatalf("leak %q", secret)
				}
			}
		})
	}
}
func TestOpenCodeSQLiteMixedOwnershipAndFullHistory(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1+`CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT);`)
	for _, id := range []string{"migrated", "legacy"} {
		insertOpenCode(t, db, `INSERT INTO session VALUES(?,?,?)`, id, "/private", "2")
	}
	for _, id := range []string{"migrated", "legacy"} {
		insertOpenCode(t, db, `INSERT INTO message VALUES(?,?,?,?)`, "old-"+id, id, 1000, `{"role":"assistant","tokens":{"input":99}}`)
	}
	insertOpenCode(t, db, `INSERT INTO session_message VALUES(?,?,?,?,?,?)`, "new", "migrated", "assistant", 1, 1001, `{"tokens":{"input":7}}`)
	got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil || len(got.Records) != 2 || got.Records[0].NativeKey != "old-legacy" || got.Records[1].NativeKey != "new" || got.Records[0].Offset != 1 || got.Records[1].Offset != 2 {
		t.Fatalf("ownership: %+v %v", got, err)
	}
	for i := 0; i < 5100; i++ {
		insertOpenCode(t, db, `INSERT INTO message VALUES(?,?,?,?)`, "msg_"+strings.Repeat("x", i%3)+"_"+strconvI(i), "legacy", int64(2000+i), `{"role":"user"}`)
	}
	got, err = ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil || len(got.Records) != 5102 || got.Records[len(got.Records)-1].Timestamp.UnixMilli() != 7099 {
		t.Fatalf("history: %d %v", len(got.Records), err)
	}
}
func strconvI(n int) string { return fmt.Sprintf("%d", n) }

func TestOpenCodeSQLiteFailsClosed(t *testing.T) {
	for _, tc := range []struct{ name, schema, extra string }{
		{"missing", ocSession, ""}, {"bad-layout", ocSession + `CREATE TABLE session_message(id TEXT);`, ""},
		{"orphan", ocV1, `INSERT INTO message VALUES('msg','absent',1,'{"role":"user"}')`},
		{"malformed", ocV1, `INSERT INTO session VALUES('ses','', '');INSERT INTO message VALUES('msg','ses',1,'{broken')`},
		{"oversize", ocV1, `INSERT INTO session VALUES('ses','', '');`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, source := openCodeMetadataFixture(t, tc.schema)
			if tc.extra != "" {
				insertOpenCode(t, db, tc.extra)
			}
			if tc.name == "oversize" {
				insertOpenCode(t, db, `INSERT INTO message VALUES(?,?,?,?)`, "msg", "ses", 1, `{"role":"user","text":"`+strings.Repeat("x", maxTranscriptLineSize)+`"}`)
			}
			got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
			if err == nil || len(got.Records) != 0 || got.Reset || got.Partial || strings.Contains(err.Error(), source.Path) {
				t.Fatalf("not closed: %+v %v", got, err)
			}
		})
	}
}
func TestOpenCodeSQLiteReadOnly(t *testing.T) {
	db, s := openCodeMetadataFixture(t, ocV1)
	insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
	_ = db.Close()
	info, err := os.Stat(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadLocalOpenCodeSQLite(context.Background(), s)
	if err != nil || !got.Reset {
		t.Fatalf("empty: %+v %v", got, err)
	}
	after, _ := os.Stat(s.Path)
	if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		t.Fatal("database changed")
	}
}

func TestOpenCodeSQLiteWALPinnedSchemaAndRows(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1)
	insertOpenCode(t, db, `PRAGMA journal_mode=WAL`)
	insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
	insertOpenCode(t, db, `INSERT INTO message VALUES('first','ses',1000,'{"role":"user"}')`)
	got, err := readLocalOpenCodeSQLite(context.Background(), source, func() {
		// This write commits after schema discovery but before reading session/message.
		insertOpenCode(t, db, `INSERT INTO message VALUES('second','ses',2000,'{"role":"user"}')`)
		insertOpenCode(t, db, `CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT)`)
	})
	if err != nil || len(got.Records) != 1 || got.Records[0].NativeKey != "first" || got.Cursor.SourceID == "" || got.Cursor.SourceSize <= 0 {
		t.Fatalf("torn WAL read: %+v %v", got, err)
	}
	later, err := ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil || len(later.Records) != 2 {
		t.Fatalf("next snapshot: %+v %v", later, err)
	}
}

func TestOpenCodeSQLiteRejectsReplacedSource(t *testing.T) {
	for _, stage := range []string{"after-schema", "after-read"} {
		t.Run(stage, func(t *testing.T) {
			db, source := openCodeMetadataFixture(t, ocV1)
			insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
			insertOpenCode(t, db, `INSERT INTO message VALUES('first','ses',1000,'{"role":"user"}')`)
			original, err := ReadLocalOpenCodeSQLite(context.Background(), source)
			if err != nil || original.Cursor.SourceID == "" {
				t.Fatalf("baseline: %+v %v", original, err)
			}
			again, err := ReadLocalOpenCodeSQLite(context.Background(), source)
			if err != nil || again.Cursor != original.Cursor {
				t.Fatalf("unchanged source identity: %+v / %+v %v", original.Cursor, again.Cursor, err)
			}
			blocked := false
			replace := func() {
				if err := os.Rename(source.Path, source.Path+".detached"); err != nil {
					blocked = windowsLockedRename(t, err)
					if !blocked {
						t.Fatal(err)
					}
					return
				}
				// Identical bytes and mtime must not pass physical identity validation.
				data, err := os.ReadFile(source.Path + ".detached")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(source.Path, data, 0600); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(source.Path + ".detached")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(source.Path, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			var afterSchema, afterRead func()
			if stage == "after-schema" {
				afterSchema = replace
			} else {
				afterRead = replace
			}
			got, err := readLocalOpenCodeSQLiteWithHooks(context.Background(), source, afterSchema, afterRead)
			if blocked {
				if err != nil || len(got.Records) != 1 || got.Cursor != original.Cursor {
					t.Fatalf("locked source changed snapshot: %+v %v", got, err)
				}
				return
			}
			if err == nil || got.Reset || got.Partial || len(got.Records) != 0 || got.Cursor != (ClockoliJSONLCursor{}) || strings.Contains(err.Error(), source.Path) {
				t.Fatalf("replacement published: %+v %v", got, err)
			}
			replaced, err := ReadLocalOpenCodeSQLite(context.Background(), source)
			if err != nil || replaced.Cursor.SourceID == original.Cursor.SourceID || replaced.Cursor.SourceSize != original.Cursor.SourceSize {
				t.Fatalf("new physical identity: %+v / %+v %v", original.Cursor, replaced.Cursor, err)
			}
		})
	}
}

func TestOpenCodeSQLiteRejectsOpeningWindowReplacement(t *testing.T) {
	for _, wal := range []bool{false, true} {
		for _, restore := range []bool{false, true} {
			name := fmt.Sprintf("wal=%t/restore=%t", wal, restore)
			t.Run(name, func(t *testing.T) {
				db, source := openCodeMetadataFixture(t, ocV1)
				if wal {
					insertOpenCode(t, db, `PRAGMA journal_mode=WAL`)
				}
				insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
				insertOpenCode(t, db, `INSERT INTO message VALUES('first','ses',1000,'{"role":"user"}')`)
				if !wal {
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
				}
				original, err := os.Stat(source.Path)
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(source.Path)
				if err != nil {
					t.Fatal(err)
				}
				replacement := source.Path + ".replacement"
				if err := os.WriteFile(replacement, data, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(replacement, original.ModTime(), original.ModTime()); err != nil {
					t.Fatal(err)
				}
				detached := source.Path + ".detached"
				blocked := false
				beforeOpen := func() {
					if err := os.Rename(source.Path, detached); err != nil {
						blocked = windowsLockedRename(t, err)
						if !blocked {
							t.Fatal(err)
						}
						return
					}
					if err := os.Rename(replacement, source.Path); err != nil {
						t.Fatal(err)
					}
				}
				deferRestore := false
				afterOpen := func() {
					if !restore || blocked {
						return
					}
					if err := os.Rename(source.Path, replacement); err != nil {
						// SQLite denies a second move while B is open on Windows.
						// Still require the identity rejection below, then restore A.
						if windowsLockedRename(t, err) {
							deferRestore = true
							return
						}
						t.Fatal(err)
					}
					if err := os.Rename(detached, source.Path); err != nil {
						t.Fatal(err)
					}
				}
				read, err := readLocalOpenCodeSQLiteWithOpeningHooks(context.Background(), source, beforeOpen, afterOpen, nil, nil)
				if deferRestore {
					if e := os.Rename(source.Path, replacement); e != nil {
						t.Fatal(e)
					}
					if e := os.Rename(detached, source.Path); e != nil {
						t.Fatal(e)
					}
					if info, e := os.Stat(source.Path); e != nil || !os.SameFile(info, original) {
						t.Fatal("original file not restored")
					}
				}
				if blocked {
					atPath, statErr := os.Stat(source.Path)
					if err != nil || statErr != nil || !os.SameFile(original, atPath) || !read.Reset || read.Partial || read.Cursor.Offset != 0 || read.Cursor.SourceSize == 0 || read.Cursor.SourceID == "" || len(read.Records) != 1 || read.Records[0].NativeKey != "first" {
						t.Fatalf("locked opening source changed: %+v %v %v", read, err, statErr)
					}
					return
				}
				if err == nil || read.Reset || read.Partial || len(read.Records) != 0 || read.Cursor != (ClockoliJSONLCursor{}) || strings.Contains(err.Error(), source.Path) {
					t.Fatalf("opening-window substitution published: %+v %v", read, err)
				}
			})
		}
	}
}

func TestOpenCodeSQLiteRejectsTruncatedOrDetachedSource(t *testing.T) {
	for _, stage := range []string{"truncated", "detached"} {
		t.Run(stage, func(t *testing.T) {
			db, source := openCodeMetadataFixture(t, ocV1)
			insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
			insertOpenCode(t, db, `INSERT INTO message VALUES('first','ses',1000,'{"role":"user"}')`)
			blocked := false
			got, err := readLocalOpenCodeSQLiteWithHooks(context.Background(), source, nil, func() {
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				if stage == "truncated" {
					if err := os.Truncate(source.Path, 0); err != nil {
						t.Fatal(err)
					}
				} else if err := os.Rename(source.Path, source.Path+".detached"); err != nil {
					blocked = windowsLockedRename(t, err)
					if !blocked {
						t.Fatal(err)
					}
				}
			})
			if blocked {
				if err != nil || !got.Reset || got.Partial || got.Cursor.Offset != 0 || got.Cursor.SourceSize == 0 || got.Cursor.SourceID == "" || len(got.Records) != 1 || got.Records[0].NativeKey != "first" {
					t.Fatalf("locked source changed snapshot: %+v %v", got, err)
				}
				return
			}
			if err == nil || got.Reset || got.Partial || len(got.Records) != 0 || got.Cursor != (ClockoliJSONLCursor{}) || strings.Contains(err.Error(), source.Path) {
				t.Fatalf("source change published: %+v %v", got, err)
			}
		})
	}
}

func TestOpenCodeSQLiteCompactionOwnsMigratedSession(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1+`CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT);`)
	insertOpenCode(t, db, `INSERT INTO session VALUES('migrated','','')`)
	insertOpenCode(t, db, `INSERT INTO message VALUES('frozen','migrated',1000,'{"role":"assistant","tokens":{"input":999}}')`)
	insertOpenCode(t, db, `INSERT INTO session_message VALUES('compact','migrated','compaction',1,2000,'{"summary":"private"}')`)
	got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil || !got.Reset || len(got.Records) != 0 {
		t.Fatalf("frozen row retained: %+v %v", got, err)
	}
}

func TestOpenCodeSQLiteNullableCountersAndTotalBudget(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1)
	insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
	insertOpenCode(t, db, `INSERT INTO message VALUES('nullable','ses',1000,'{"role":"assistant","tokens":{"input":null,"output":2}}')`)
	got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil || len(got.Records) != 1 || got.Records[0].Usage == nil || got.Records[0].Usage.Input != nil || got.Records[0].Usage.Output == nil || *got.Records[0].Usage.Output != 2 {
		t.Fatalf("nullable counters: %+v %v", got, err)
	}
	payload := `{"role":"user","text":"` + strings.Repeat("x", 900000) + `"}`
	for i := 0; i < 75; i++ {
		insertOpenCode(t, db, `INSERT INTO message VALUES(?,?,?,?)`, fmt.Sprintf("large-%d", i), "ses", int64(2000+i), payload)
	}
	got, err = ReadLocalOpenCodeSQLite(context.Background(), source)
	if err == nil || len(got.Records) != 0 || got.Reset {
		t.Fatalf("budget published prefix: %d %v", len(got.Records), err)
	}
}

func TestOpenCodeSQLiteRejectsInvalidUsageAndDuplicateIDs(t *testing.T) {
	for _, payload := range []string{`{"role":"assistant","tokens":{"input":-1}}`, `{"role":"assistant","tokens":{"output":1.5}}`, `{"role":"assistant","tokens":{"cache":{"write":"17"}}}`, `[]`} {
		db, source := openCodeMetadataFixture(t, ocV1)
		insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
		insertOpenCode(t, db, `INSERT INTO message VALUES(?,?,?,?)`, "bad", "ses", 1000, payload)
		got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
		if err == nil || got.Reset || len(got.Records) != 0 || strings.Contains(err.Error(), payload) {
			t.Fatalf("invalid usage accepted: %+v %v", got, err)
		}
	}
	db, source := openCodeMetadataFixture(t, ocV1)
	insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
	insertOpenCode(t, db, `INSERT INTO message VALUES('duplicate','ses',1000,'{"role":"user"}'),('duplicate','ses',2000,'{"role":"user"}')`)
	got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
	if err == nil || len(got.Records) != 0 {
		t.Fatalf("duplicate accepted: %+v %v", got, err)
	}
}

func TestOpenCodeSQLiteRejectsNestedUsageShapes(t *testing.T) {
	for _, payload := range []string{
		`{"role":"assistant","tokens":[]}`,
		`{"role":"assistant","tokens":"private"}`,
		`{"role":"assistant","tokens":{"cache":[]}}`,
		`{"role":"assistant","tokens":{"cache":"private"}}`,
		`{"role":"assistant","tokens":{"cache":42}}`,
	} {
		db, source := openCodeMetadataFixture(t, ocV1)
		insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
		insertOpenCode(t, db, `INSERT INTO message VALUES('good','ses',1000,'{"role":"user"}')`)
		insertOpenCode(t, db, `INSERT INTO message VALUES(?,?,?,?)`, "bad", "ses", 2000, payload)
		got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
		if err == nil || got.Reset || got.Partial || len(got.Records) != 0 || strings.Contains(err.Error(), payload) {
			t.Fatalf("invalid nested usage published: %+v %v", got, err)
		}
	}
}

func TestOpenCodeSQLiteAllowsAbsentAndNullUsageObjects(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV2)
	insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
	for i, payload := range []string{`{}`, `{"tokens":null}`, `{"tokens":{"cache":null,"input":2}}`} {
		insertOpenCode(t, db, `INSERT INTO session_message VALUES(?,?,?,?,?,?)`, fmt.Sprintf("msg-%d", i), "ses", "assistant", i, int64(1000+i), payload)
	}
	got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil || !got.Reset || len(got.Records) != 3 || got.Records[0].Usage != nil || got.Records[1].Usage != nil || got.Records[2].Usage == nil || got.Records[2].Usage.Input == nil || *got.Records[2].Usage.Input != 2 {
		t.Fatalf("nullable usage rejected: %+v %v", got, err)
	}
}

func TestOpenCodeSQLiteRejectsUnknownMessageGeneration(t *testing.T) {
	for _, name := range []string{"session_message_v3", "message_v3"} {
		db, source := openCodeMetadataFixture(t, ocV1+`CREATE TABLE "`+name+`"(id TEXT);`)
		insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
		insertOpenCode(t, db, `INSERT INTO message VALUES('good','ses',1000,'{"role":"user"}')`)
		got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
		if err == nil || got.Reset || got.Partial || len(got.Records) != 0 || strings.Contains(err.Error(), name) {
			t.Fatalf("unknown generation published: %+v %v", got, err)
		}
	}
}

func TestOpenCodeSQLiteRejectsOversizedScalarTypes(t *testing.T) {
	for _, tc := range []struct {
		name, table, column string
		value               any
	}{
		{"v1-time-text", "message", "time_created", strings.Repeat("9", 2*maxTranscriptLineSize)},
		{"v1-time-blob", "message", "time_created", []byte(strings.Repeat("x", 2*maxTranscriptLineSize))},
		{"v2-time-text", "session_message", "time_created", strings.Repeat("9", 2*maxTranscriptLineSize)},
		{"v2-seq-blob", "session_message", "seq", []byte(strings.Repeat("x", 2*maxTranscriptLineSize))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := ocV1
			if tc.table == "session_message" {
				schema = ocV2
			}
			db, source := openCodeMetadataFixture(t, schema)
			insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
			if tc.table == "message" {
				insertOpenCode(t, db, `INSERT INTO message VALUES('good','ses',1000,'{"role":"user"}')`)
				insertOpenCode(t, db, `INSERT INTO message VALUES('bad','ses',?, '{"role":"user"}')`, tc.value)
			} else {
				insertOpenCode(t, db, `INSERT INTO session_message VALUES('good','ses','user',0,1000,'{}')`)
				if tc.column == "seq" {
					insertOpenCode(t, db, `INSERT INTO session_message VALUES('bad','ses','user',?,2000,'{}')`, tc.value)
				} else {
					insertOpenCode(t, db, `INSERT INTO session_message VALUES('bad','ses','user',1,?,'{}')`, tc.value)
				}
			}
			got, err := ReadLocalOpenCodeSQLite(context.Background(), source)
			if err == nil || got.Reset || got.Partial || len(got.Records) != 0 || strings.Contains(err.Error(), source.Path) {
				t.Fatalf("oversized scalar published: %+v %v", got, err)
			}
		})
	}
}

func TestOpenCodeSQLiteSnapshotOffsetsStableAndDistinct(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1)
	insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
	// Insert out of order, including same-role assistant observations with usage.
	for i := 5101; i >= 0; i-- {
		insertOpenCode(t, db, `INSERT INTO message VALUES(?,?,?,?)`, fmt.Sprintf("native-%d", i), "ses", int64(1000+i), `{"role":"assistant","tokens":{"input":1}}`)
	}
	first, err := ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil || !first.Reset || len(first.Records) != 5102 {
		t.Fatalf("first snapshot: count=%d err=%v", len(first.Records), err)
	}
	second, err := ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil || len(second.Records) != len(first.Records) {
		t.Fatalf("second snapshot: count=%d err=%v", len(second.Records), err)
	}
	seen := map[int64]bool{}
	for i, r := range first.Records {
		if r.Offset <= 0 || seen[r.Offset] || r.Offset != int64(i+1) || r.Offset != second.Records[i].Offset || r.NativeKey != second.Records[i].NativeKey || r.Usage == nil || second.Records[i].Usage == nil {
			t.Fatalf("unstable or duplicate offset at %d: %+v / %+v", i, r, second.Records[i])
		}
		seen[r.Offset] = true
	}
}

func TestOpenCodeSQLiteRejectsUnserializableTimestamp(t *testing.T) {
	for _, schema := range []string{ocV1, ocV2} {
		db, source := openCodeMetadataFixture(t, schema)
		insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
		if schema == ocV1 {
			insertOpenCode(t, db, `INSERT INTO message VALUES('good','ses',1000,'{"role":"user"}')`)
			insertOpenCode(t, db, `INSERT INTO message VALUES('bad','ses',?,'{"role":"user"}')`, int64(math.MaxInt64))
		} else {
			insertOpenCode(t, db, `INSERT INTO session_message VALUES('good','ses','assistant',0,1000,'{}')`)
			insertOpenCode(t, db, `INSERT INTO session_message VALUES('bad','ses','assistant',1,?,'{}')`, int64(math.MaxInt64))
		}
		read, err := ReadLocalOpenCodeSQLite(context.Background(), source)
		if err == nil || read.Reset || len(read.Records) != 0 {
			t.Fatalf("invalid time published: %+v %v", read, err)
		}
	}
}

func TestOpenCodeSQLiteBoundsSchemaNamesNotDefaults(t *testing.T) {
	longDefault := strings.Repeat("x", 2*openCodeMetadataRowBudget)
	for _, oversizedName := range []bool{false, true} {
		schema := ocV1 + `ALTER TABLE message ADD COLUMN extra TEXT DEFAULT '` + longDefault + `';`
		if oversizedName {
			schema += `ALTER TABLE message ADD COLUMN "` + strings.Repeat("n", openCodeMetadataRowBudget+1) + `" TEXT;`
		}
		db, source := openCodeMetadataFixture(t, schema)
		insertOpenCode(t, db, `INSERT INTO session VALUES('ses','','')`)
		insertOpenCode(t, db, `INSERT INTO message(id,session_id,time_created,data) VALUES('m','ses',1000,'{"role":"user"}')`)
		read, err := ReadLocalOpenCodeSQLite(context.Background(), source)
		if oversizedName {
			if err == nil || read.Reset || len(read.Records) != 0 {
				t.Fatalf("oversized schema name accepted: %+v %v", read, err)
			}
		} else if err != nil || !read.Reset || len(read.Records) != 1 {
			t.Fatalf("large unprojected default rejected: %+v %v", read, err)
		}
	}
}

func TestOpenCodeNativeResponseMetadata(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1)
	insertOpenCode(t, db, "INSERT INTO session VALUES('s','/private','1')")
	for i, finish := range []string{"tool-calls", "stop"} {
		payload := fmt.Sprintf(`{"role":"assistant","parentID":"p","modelID":"gpt-5","finish":"%s","time":{"completed":300},"tokens":{"input":10,"output":2,"total":15,"reasoning":1,"cache":{"read":2,"write":0}}}`, finish)
		insertOpenCode(t, db, "INSERT INTO message VALUES(?,?,?,?)", fmt.Sprint("m", i), "s", 100+i, payload)
	}
	read, err := ReadLocalOpenCodeSQLite(context.Background(), source)
	if err != nil || len(read.Records) != 2 {
		t.Fatalf("read: %v", err)
	}
	a, b := read.Records[0], read.Records[1]
	if a.CompletedMS != 0 || b.CompletedMS != 300 || b.NativeTotal == nil || *b.NativeTotal != 15 || b.Model != "gpt-5" || b.TurnID != "p" {
		t.Fatalf("terminal %+v", b)
	}
}
