//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const ocPart = `CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER);`

func TestOpenCodeDirectUserTextPinnedJoin(t *testing.T) {
	for _, tc := range []struct{ name, schema, table string }{
		{"v1", ocV1 + ocPart, "message"},
		{"v2", ocV2 + ocPart, "session_message"},
		{"v2-renamed", `CREATE TABLE session_v2(id TEXT);CREATE TABLE session_message(id TEXT,session_id TEXT,type TEXT,seq INTEGER,time_created INTEGER,data TEXT);` + ocPart, "session_message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, source := openCodeMetadataFixture(t, tc.schema)
			session := "session"
			if tc.name == "v2-renamed" {
				session = "session_v2"
			}
			insertOpenCode(t, db, `INSERT INTO `+session+`(id) VALUES('s')`)
			if tc.table == "message" {
				insertOpenCode(t, db, `INSERT INTO message VALUES('u','s',1000,'{"role":"user","title":"private title"}')`)
				insertOpenCode(t, db, `INSERT INTO message VALUES('a','s',1001,'{"role":"assistant"}')`)
			} else {
				insertOpenCode(t, db, `INSERT INTO session_message VALUES('u','s','user',1,1000,'{"text":"embedded private title"}')`)
				insertOpenCode(t, db, `INSERT INTO session_message VALUES('a','s','assistant',2,1001,'{}')`)
			}
			insertOpenCode(t, db, `PRAGMA journal_mode=WAL`)
			insertOpenCode(t, db, `INSERT INTO part VALUES('p','u','s','{"type":"text","text":"Fix task X"}',1000)`)
			insertOpenCode(t, db, `INSERT INTO part VALUES('auto','u','s','{"type":"text","synthetic":true,"text":"machine context"}',1000)`)
			insertOpenCode(t, db, `INSERT INTO part VALUES('attachment','u','s','{"type":"file","url":"file:///private"}',1000)`)
			insertOpenCode(t, db, `INSERT INTO part VALUES('q','u','s','{"type":"text","text":"Run tests"}',1002)`)
			insertOpenCode(t, db, `INSERT INTO part VALUES('tool','u','s','{"type":"tool","state":{"output":"tool secret"}}',1000)`)
			insertOpenCode(t, db, `INSERT INTO part VALUES('assistant','a','s','{"type":"text","text":"assistant secret"}',1001)`)
			ordinary, err := ReadLocalOpenCodeSQLite(context.Background(), source)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
			if err != nil {
				t.Fatal(err)
			}
			if got.Read.Cursor != ordinary.Cursor || len(got.Read.Records) != 2 || len(got.Text) != 1 {
				t.Fatalf("join: %+v %v", got, err)
			}
			key := OpenCodeDirectUserKey{SessionID: "s", MessageID: "u", Ordinal: got.Read.Records[0].Offset}
			if got.Text[key] != "Fix task X\nRun tests" {
				t.Fatalf("missing native join: %+v", got.Text)
			}
			again, err := ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
			if err != nil || again.Read.Cursor != got.Read.Cursor || again.Text[key] != got.Text[key] {
				t.Fatalf("unstable read: %v", err)
			}
		})
	}
}

func TestOpenCodeDirectUserTextFailsClosed(t *testing.T) {
	for _, tc := range []struct{ name, partSchema, data, session string }{
		{"missing-part", "", "", ""},
		{"wrong-schema", `CREATE TABLE part(id TEXT,message_id TEXT,data TEXT);`, "", ""},
		{"malformed", ocPart, "{broken", "s"},
		{"wrong-session", ocPart, `{"type":"text","text":"secret"}`, "other"},
		{"unknown-type", ocPart, `{"type":"future","text":"secret"}`, "s"},
		{"nontext", ocPart, `{"type":"text","text":123}`, "s"},
		{"too-long", ocPart, `{"type":"text","text":"` + strings.Repeat("x", 16385) + `"}`, "s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, source := openCodeMetadataFixture(t, ocV1+tc.partSchema)
			insertOpenCode(t, db, `INSERT INTO session(id) VALUES('s')`)
			insertOpenCode(t, db, `INSERT INTO message VALUES('u','s',1000,'{"role":"user"}')`)
			if tc.data != "" {
				insertOpenCode(t, db, `INSERT INTO part VALUES('p','u',?, ?,1000)`, tc.session, tc.data)
			}
			got, err := ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
			if err == nil || len(got.Text) != 0 || got.Read.Reset || got.Read.Cursor.SourceID != "" {
				t.Fatalf("accepted incomplete text: %+v %v", got, err)
			}
		})
	}
}

func TestOpenCodeDirectUserTextWALSnapshotAndReplacement(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1+ocPart)
	insertOpenCode(t, db, `PRAGMA journal_mode=WAL`)
	insertOpenCode(t, db, `INSERT INTO session(id) VALUES('s')`)
	insertOpenCode(t, db, `INSERT INTO message VALUES('u','s',1000,'{"role":"user"}')`)
	insertOpenCode(t, db, `INSERT INTO part VALUES('p','u','s','{"type":"text","text":"before"}',1000)`)
	read, text, err := readLocalOpenCodeSQLiteSnapshot(context.Background(), source, true, nil, nil, func() { insertOpenCode(t, db, `UPDATE part SET data='{"type":"text","text":"after"}' WHERE id='p'`) }, nil)
	key := OpenCodeDirectUserKey{SessionID: "s", MessageID: "u", Ordinal: 1}
	if err != nil || text[key] != "before" || !read.Reset {
		t.Fatalf("unpinned WAL projection: %v", err)
	}
	later, err := ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
	if err != nil || later.Text[key] != "after" || later.Read.Cursor != read.Cursor {
		t.Fatalf("WAL update or cursor: %v", err)
	}
	if e := db.Close(); e != nil {
		t.Fatal(e)
	}
	_, _, err = readLocalOpenCodeSQLiteSnapshot(context.Background(), source, true, nil, nil, nil, func() {
		replacement := filepath.Join(t.TempDir(), "replacement.db")
		content, e := os.ReadFile(source.Path)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(replacement, content, 0600); e != nil {
			t.Fatal(e)
		}
		if e = replacePinnedFixture(replacement, source.Path); e != nil {
			t.Fatal(e)
		}
	})
	if err == nil {
		t.Fatal("published text after source replacement")
	}
}

func TestOpenCodeDirectUserTextDuplicatePartsAndUnselectedContent(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1+ocPart)
	insertOpenCode(t, db, `INSERT INTO session(id) VALUES('s')`)
	insertOpenCode(t, db, `INSERT INTO message VALUES('u','s',1000,'{"role":"user"}')`)
	insertOpenCode(t, db, `INSERT INTO message VALUES('a','s',1001,'{"role":"assistant"}')`)
	insertOpenCode(t, db, `INSERT INTO part VALUES('p','u','s','{"type":"text","text":"safe"}',1000)`)
	insertOpenCode(t, db, `INSERT INTO part VALUES('bad','a','s','{malformed',1001)`)
	got, err := ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
	if err != nil || len(got.Text) != 1 {
		t.Fatalf("assistant content affected selected user: %v", err)
	}
	insertOpenCode(t, db, `INSERT INTO part VALUES('p','u','s','{"type":"text","text":"duplicate"}',1001)`)
	bad, err := ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
	if err == nil || bad.Read.Reset || len(bad.Text) != 0 {
		t.Fatalf("duplicate part accepted: %v", err)
	}
}

func TestOpenCodeDirectUserTextRejectsOversizedTitleAndPart(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1+ocPart)
	insertOpenCode(t, db, `INSERT INTO session(id) VALUES('s')`)
	insertOpenCode(t, db, `INSERT INTO message VALUES('u','s',1000,?)`, `{"role":"user","title":"`+strings.Repeat("x", openCodeMetadataRowBudget)+`"}`)
	got, err := ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
	if err == nil || got.Read.Reset || len(got.Text) != 0 {
		t.Fatalf("oversized title accepted: %v", err)
	}
	insertOpenCode(t, db, `UPDATE message SET data='{"role":"user"}' WHERE id='u'`)
	insertOpenCode(t, db, `INSERT INTO part VALUES('p','u','s',?,1000)`, `{"type":"text","text":"safe","title":"`+strings.Repeat("x", openCodeMetadataRowBudget)+`"}`)
	got, err = ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
	if err == nil || got.Read.Reset || len(got.Text) != 0 {
		t.Fatalf("oversized part accepted: %v", err)
	}
}

func TestOpenCodeDirectUserTextRejectsOversizedSortKey(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV1+ocPart)
	insertOpenCode(t, db, `INSERT INTO session(id) VALUES('s')`)
	insertOpenCode(t, db, `INSERT INTO message VALUES('u','s',1000,'{"role":"user"}')`)
	insertOpenCode(t, db, `INSERT INTO part VALUES('p','u','s','{"type":"text","text":"safe"}',?)`, strings.Repeat("x", openCodeMetadataRowBudget+1))
	got, err := ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
	if err == nil || got.Read.Reset || len(got.Text) != 0 {
		t.Fatalf("oversized noninteger part sort key accepted: %v", err)
	}
}

func TestOpenCodeDirectUserTextV2WithoutPartFailsClosed(t *testing.T) {
	db, source := openCodeMetadataFixture(t, ocV2)
	insertOpenCode(t, db, `PRAGMA journal_mode=WAL`)
	insertOpenCode(t, db, `INSERT INTO session(id) VALUES('s')`)
	insertOpenCode(t, db, `INSERT INTO session_message VALUES('u','s','user',1,1000,'{"text":"embedded prompt"}')`)
	got, err := ReadLocalOpenCodeSQLiteDirectUserText(context.Background(), source)
	if err == nil || got.Read.Reset || len(got.Text) != 0 {
		t.Fatalf("v2 embedded prompt bypassed part-only contract: %v", err)
	}
}
