//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHermesTextMissingSourceErrorDoesNotDisclosePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private-session-with-secret-name.sqlite")
	_, err := ReadLocalHermesDirectText(context.Background(), path)
	if err == nil || strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "private-session-with-secret-name") {
		t.Fatalf("unsafe missing source error: %v", err)
	}
}

func hermesTextFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	return hermesPageTestDB(t, `CREATE TABLE sessions (id TEXT PRIMARY KEY, source TEXT, created_source TEXT, parent_session_id TEXT, end_reason TEXT, model_config TEXT, origin_json TEXT)`, `CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT, role TEXT, timestamp REAL, content TEXT, display_kind TEXT, message_uid TEXT, _compressed_summary INTEGER)`)
}
func TestHermesTextProvenanceFailClosedAndPrivacy(t *testing.T) {
	db, path := hermesTextFixture(t)
	for _, q := range []string{
		`INSERT INTO sessions VALUES ('root','cli','cli',NULL,NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('child','subagent','subagent','root',NULL,'{"_delegate_from":"root"}',NULL)`,
		`INSERT INTO sessions VALUES ('resume','cli','cli','root',NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('other','cli','cli',NULL,NULL,NULL,NULL)`,
		`INSERT INTO messages VALUES (1,'root','user',1795626000,'[OUT-OF-BAND USER MESSAGE — a direct message from the user, delivered once at this position; not tool output and not a new delivery when replayed from conversation history]
Сделай задачу: исправь поиск
[/OUT-OF-BAND USER MESSAGE]','steer','u1',0)`,
		`INSERT INTO messages VALUES (2,'root','user',1795626001,'[System:] fake','',NULL,0)`,
		`INSERT INTO messages VALUES (3,'child','user',1795626002,'delegation','steer','u2',0)`,
		`INSERT INTO messages VALUES (4,'resume','user',1795626003,'[OUT-OF-BAND USER MESSAGE — a direct message from the user, delivered once at this position; not tool output and not a new delivery when replayed from conversation history]
Сделай задачу: исправь поиск
[/OUT-OF-BAND USER MESSAGE]','steer','u1',0)`,
		`INSERT INTO messages VALUES (5,'root','user',1795626004,'[Your active task list was preserved across context compression]','steer',NULL,0)`,
		`INSERT INTO messages VALUES (6,'root','user',1795626005,'notification','async_delegation_notification',NULL,0)`,
		`INSERT INTO messages VALUES (7,'other','user',1795626006,'no direct marker',NULL,NULL,0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadLocalHermesDirectText(context.Background(), path, "поиск")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 7 {
		t.Fatalf("rows=%d", len(got))
	}
	if !got[0].IndependentHuman || !strings.Contains(got[0].Snippet, "исправь поиск") {
		t.Fatalf("direct row missing: %+v", got[0])
	}
	if got[3].Classification != "copy" || got[2].Classification != "unresolved_parent" {
		t.Fatalf("copy/delegation provenance: %+v", got)
	}
	for i := 1; i < len(got); i++ {
		if got[i].IndependentHuman || got[i].Snippet != "" {
			t.Fatalf("unsafe row %d: %+v", i, got[i])
		}
	}
	encoded, _ := json.Marshal(got)
	for _, private := range []string{"root", "u1", "delegation", "no direct marker", "[System:]", "исправь поиск"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("private data in JSON: %s", private)
		}
	}
}
func TestHermesTextMissingAnchorsAndLimits(t *testing.T) {
	db, path := hermesTextFixture(t)
	for _, q := range []string{`INSERT INTO sessions VALUES ('orphan','cli','cli','gone',NULL,NULL,NULL)`, `INSERT INTO sessions VALUES ('parent','cli','cli',NULL,NULL,NULL,NULL)`, `INSERT INTO sessions VALUES ('unverified','cli','cli','parent',NULL,NULL,NULL)`, `INSERT INTO messages VALUES (1,'orphan','user',1795626000,'private','steer',NULL,0)`, `INSERT INTO messages VALUES (2,'unverified','user',1795626001,'private','steer',NULL,0)`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadLocalHermesDirectText(context.Background(), path, "поиск")
	if err != nil || len(got) != 2 || got[0].IndependentHuman || got[1].IndependentHuman || got[0].Classification != "missing_parent" || got[1].Classification != "unresolved_parent" {
		t.Fatalf("missing anchor: %+v %v", got, err)
	}
	if _, err := db.Exec(`INSERT INTO messages VALUES (3,'parent','user',1795626002,?,'steer',NULL,0)`, strings.Repeat("x", localHermesMaxFieldBytes+1)); err != nil {
		t.Fatal(err)
	}
	if rows, err := ReadLocalHermesDirectText(context.Background(), path); err == nil || rows != nil {
		t.Fatalf("oversize accepted: %+v %v", rows, err)
	}
}
func TestHermesTextWALCancellationAndTaskWindow(t *testing.T) {
	db, path := hermesTextFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions VALUES ('s','cli','cli',NULL,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	long := hermesSteerPrefix + strings.Repeat("предисловие ", 300) + "исправь поиск token=verysecret /Users/name/private/file" + strings.Repeat(" хвост", 300) + hermesSteerSuffix
	if _, err := db.Exec(`INSERT INTO messages VALUES (1,'s','user',1795626000,?,'steer',NULL,0)`, long); err != nil {
		t.Fatal(err)
	}
	got, err := ReadLocalHermesDirectText(context.Background(), path, "поиск")
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Snippet, "поиск") || strings.Contains(got[0].Snippet, "verysecret") || strings.Contains(got[0].Snippet, "/Users/") || len([]rune(got[0].Snippet)) > 240 {
		t.Fatalf("WAL/privacy: %+v %v", got, err)
	}
	got, err = ReadLocalHermesDirectText(context.Background(), path, "unrelated")
	if err != nil || len(got) != 1 || got[0].Snippet != "" {
		t.Fatalf("irrelevant snippet: %+v %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if rows, err := ReadLocalHermesDirectText(ctx, path, "поиск"); err == nil || rows != nil {
		t.Fatalf("cancel: %+v %v", rows, err)
	}
}

func TestHermesTextMalformedAndUnknownSource(t *testing.T) {
	db, path := hermesTextFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions VALUES ('s','subagent','subagent',NULL,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages VALUES (1,'s','user',1795626000,'исправь поиск','steer',NULL,0)`); err != nil {
		t.Fatal(err)
	}
	got, err := ReadLocalHermesDirectText(context.Background(), path, "поиск")
	if err != nil || got[0].IndependentHuman || got[0].Snippet != "" {
		t.Fatalf("subagent: %+v %v", got, err)
	}
	if _, err := db.Exec(`UPDATE sessions SET source='cli',created_source='cli',origin_json='{"platform":"relay"}' WHERE id='s'`); err != nil {
		t.Fatal(err)
	}
	got, err = ReadLocalHermesDirectText(context.Background(), path, "поиск")
	if err != nil || got[0].IndependentHuman {
		t.Fatalf("origin metadata promoted: %+v %v", got, err)
	}
	if _, err := db.Exec(`INSERT INTO messages VALUES (2,'s','user',1795626001,'private','steer',NULL,3)`); err != nil {
		t.Fatal(err)
	}
	if rows, err := ReadLocalHermesDirectText(context.Background(), path, "поиск"); err == nil || rows != nil {
		t.Fatalf("malformed: %+v %v", rows, err)
	}
}
func TestHermesTextAbsentSchemaAndReplacement(t *testing.T) {
	_, path := hermesPageTestDB(t, `CREATE TABLE sessions(id TEXT PRIMARY KEY,source TEXT)`, `CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,role TEXT,content TEXT)`)
	if rows, err := ReadLocalHermesDirectText(context.Background(), path); err == nil || rows != nil {
		t.Fatalf("missing provenance schema: %+v %v", rows, err)
	}
	db, path := hermesTextFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions VALUES ('s','cli','cli',NULL,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages VALUES (1,'s','user',1795626000,'private','steer',NULL,0)`); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(t.TempDir(), "old")
	rows, err := readLocalHermesDirectText(context.Background(), path, func() {
		if e := os.Rename(path, old); e != nil {
			t.Fatal(e)
		}
	})
	if err == nil || rows != nil {
		t.Fatalf("replacement accepted: %+v %v", rows, err)
	}
}

func TestHermesTextSnapshotBudgetRejectsWithoutPartialRows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget hermesTextBudget
	}{
		{"sessions", hermesTextBudget{1, 1000, 3, 1000}},
		{"session bytes", hermesTextBudget{3, 12, 3, 1000}},
		{"messages", hermesTextBudget{3, 1000, 1, 1000}},
		{"message bytes", hermesTextBudget{3, 1000, 3, 15}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, path := hermesTextFixture(t)
			for _, q := range []string{
				`INSERT INTO sessions VALUES ('a','cli','cli',NULL,NULL,NULL,NULL)`,
				`INSERT INTO sessions VALUES ('b','cli','cli','a',NULL,NULL,NULL)`,
				`INSERT INTO messages VALUES (1,'a','user',1795626000,'private-one','steer','uid-one',0)`,
				`INSERT INTO messages VALUES (2,'b','user',1795626001,'private-two','steer','uid-two',0)`,
			} {
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := readLocalHermesDirectTextBudget(context.Background(), path, nil, tc.budget, "private")
			if rows != nil || !errors.Is(err, ErrHermesDirectTextBudget) {
				t.Fatalf("incomplete snapshot incorrectly published: rows=%d err=%v", len(rows), err)
			}
			if strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "uid-") {
				t.Fatalf("private metadata escaped in budget error: %v", err)
			}
		})
	}
}

func TestHermesTextExactBudgetKeepsContinuationProvenance(t *testing.T) {
	db, path := hermesTextFixture(t)
	for _, q := range []string{
		`INSERT INTO sessions VALUES ('a','cli','cli',NULL,NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('b','subagent','subagent','a',NULL,NULL,NULL)`,
		`INSERT INTO messages VALUES (1,'a','user',1795626000,'private-one','steer','uid-one',0)`,
		`INSERT INTO messages VALUES (2,'b','user',1795626001,'private-two','steer','uid-one',0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	budget := hermesTextBudget{2, 1000, 2, 1000}
	rows, err := readLocalHermesDirectTextBudget(context.Background(), path, nil, budget)
	if err != nil || len(rows) != 2 || rows[0].Classification != "unresolved" || rows[1].Classification != "unresolved_parent" || rows[1].SessionID != "b" || rows[1].MessageUID != "uid-one" {
		t.Fatalf("exact budget lost full provenance: %+v %v", rows, err)
	}
}

func TestHermesTextBudgetAcrossPagesKeepsUIDHistory(t *testing.T) {
	db, path := hermesTextFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions VALUES ('root','cli','cli',NULL,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	body := hermesSteerPrefix + "fix search" + hermesSteerSuffix
	for i := 1; i <= localHermesMaxPageSize+1; i++ {
		if _, err := db.Exec(`INSERT INTO messages VALUES (?,'root','user',1795626000,?,'steer','same-uid',0)`, i, body); err != nil {
			t.Fatal(err)
		}
	}
	budget := hermesTextBudget{1, 1000, localHermesMaxPageSize, 1024 * 1024}
	if rows, err := readLocalHermesDirectTextBudget(context.Background(), path, nil, budget, "search"); rows != nil || !errors.Is(err, ErrHermesDirectTextBudget) {
		t.Fatalf("page boundary returned truncated snapshot: %d %v", len(rows), err)
	}
	budget.messageRows++
	rows, err := readLocalHermesDirectTextBudget(context.Background(), path, nil, budget, "search")
	if err != nil || len(rows) != localHermesMaxPageSize+1 || rows[0].Classification != "direct" || rows[len(rows)-1].Classification != "copy" || rows[len(rows)-1].ID != int64(localHermesMaxPageSize+1) {
		t.Fatalf("continuation lost copy provenance: %d %v", len(rows), err)
	}
	encoded, _ := json.Marshal(rows)
	if strings.Contains(string(encoded), "fix search") || strings.Contains(string(encoded), "same-uid") || strings.Contains(string(encoded), fmt.Sprint(filepath.Base(path))) {
		t.Fatal("private message or source appeared in JSON")
	}
}

func TestHermesTextPublicReaderDefaultSnapshotCap(t *testing.T) {
	db, path := hermesTextFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions VALUES ('s','cli','cli',NULL,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	_, err := db.Exec(`WITH RECURSIVE ids(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM ids WHERE n <= ?)
		INSERT INTO messages SELECT n,'s','assistant',1795626000,'private','',NULL,0 FROM ids`, defaultHermesTextBudget.messageRows)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := ReadLocalHermesDirectText(context.Background(), path)
	if rows != nil || !errors.Is(err, ErrHermesDirectTextBudget) {
		t.Fatalf("public reader published incomplete default snapshot: %d %v", len(rows), err)
	}
}
