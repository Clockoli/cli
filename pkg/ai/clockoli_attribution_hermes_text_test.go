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
func hermesSealedTextFixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db, path := hermesTextFixture(t)
	for _, statement := range []string{"PRAGMA wal_checkpoint(TRUNCATE)", "PRAGMA journal_mode=DELETE"} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	return db, path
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

func TestCuratedHermesRootOnlyDoesNotInventTurns(t *testing.T) {
	db, path := hermesSealedTextFixture(t)
	for _, q := range []string{
		`INSERT INTO sessions VALUES ('root','cli','cli',NULL,NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('child','cli','cli','root',NULL,NULL,NULL)`,
		`INSERT INTO messages VALUES (1,'root','user',1795626000,'Fix private task title',NULL,'u1',0)`,
		`INSERT INTO messages VALUES (2,'child','user',1795626001,'Fix private task title',NULL,'u2',0)`,
		`INSERT INTO messages VALUES (3,'root','user',1795626002,'[System:] fake',NULL,'u3',0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ordinary, err := ReadLocalHermesDirectText(context.Background(), path, "task")
	if err != nil || len(ordinary) != 3 || ordinary[0].IndependentHuman {
		t.Fatalf("default fail-closed: %v", err)
	}
	curated, err := ReadLocalHermesDirectTextCurated(context.Background(), path, map[int64]bool{1: true, 2: true, 3: true}, "task")
	if err != nil || len(curated) != 3 || curated[0].Classification != "curated_direct" || !curated[0].IndependentHuman || curated[0].Snippet == "" || curated[1].IndependentHuman || curated[2].IndependentHuman || curated[1].Snippet != "" || curated[2].Snippet != "" {
		t.Fatalf("curated provenance was not bounded: %v", err)
	}
}
func TestCuratedNativeRootUserMetadataWithoutFabricatedSteer(t *testing.T) {
	db, path := hermesSealedTextFixture(t)
	for _, q := range []string{
		`INSERT INTO sessions VALUES ('cli','cli',NULL,NULL,NULL,'{"model":"example"}',NULL)`,
		`INSERT INTO sessions VALUES ('tui','tui',NULL,NULL,NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('delegate','cli',NULL,NULL,NULL,'{"_delegate_from":"root"}',NULL)`,
		`INSERT INTO sessions VALUES ('local','local','tui',NULL,NULL,NULL,'{"platform":"relay"}')`,
		`INSERT INTO messages VALUES (1,'cli','user',1795626000,'Fix task workflow',NULL,'u1',0)`,
		`INSERT INTO messages VALUES (2,'tui','user',1795626001,'Fix task workflow',NULL,'u2',0)`,
		`INSERT INTO messages VALUES (3,'delegate','user',1795626002,'Fix task workflow',NULL,'u3',0)`,
		`INSERT INTO messages VALUES (4,'local','user',1795626003,'Fix task workflow',NULL,'u4',0)`,
		`INSERT INTO messages VALUES (5,'cli','user',1795626004,'[System:] Fix task workflow',NULL,'u5',0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadLocalHermesDirectTextCurated(context.Background(), path, map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true}, "task")
	if err != nil || len(got) != 5 {
		t.Fatalf("native read: rows=%d err=%v", len(got), err)
	}
	for i, row := range got {
		if i < 2 && (!row.IndependentHuman || row.Classification != "curated_direct" || row.Snippet == "") || i >= 2 && (row.IndependentHuman || row.Snippet != "") {
			t.Fatalf("native root provenance at %d: classification=%s human=%v", i, row.Classification, row.IndependentHuman)
		}
	}
}
func TestCuratedLocalTUICompressionLineage(t *testing.T) {
	db, path := hermesSealedTextFixture(t)
	for _, q := range []string{
		`INSERT INTO sessions VALUES ('root','local','tui',NULL,'compression',NULL,NULL)`,
		`INSERT INTO sessions VALUES ('child','local','tui','root','compression',NULL,NULL)`,
		`INSERT INTO sessions VALUES ('grandchild','local','tui','child',NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('delegate','subagent','tui','root',NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('plain','local','tui',NULL,NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('pointer','local','tui','plain',NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('orphan','local','tui','missing',NULL,NULL,NULL)`,
		`INSERT INTO sessions VALUES ('config','local','tui','root',NULL,'{"_delegate_from":"root"}',NULL)`,
		`INSERT INTO sessions VALUES ('origin','local','tui','root',NULL,NULL,'{"platform":"relay"}')`,
		`INSERT INTO sessions VALUES ('branch','local','tui','root',NULL,'{"_branched_from":"root"}',NULL)`,
		`INSERT INTO sessions VALUES ('reset','local','tui','root',NULL,'{"_reset_from":"root"}',NULL)`,
		`INSERT INTO sessions VALUES ('uncurated-root','local','tui',NULL,'compression',NULL,NULL)`,
		`INSERT INTO sessions VALUES ('uncurated-child','local','tui','uncurated-root',NULL,NULL,NULL)`,
		`INSERT INTO messages VALUES (1,'root','user',1,'Fix task root',NULL,'same',0)`,
		`INSERT INTO messages VALUES (2,'child','user',2,'Fix task root',NULL,'same',0)`,
		`INSERT INTO messages VALUES (3,'child','user',3,'Fix task continuation',NULL,'new',0)`,
		`INSERT INTO messages VALUES (4,'grandchild','user',4,'Fix task next',NULL,'next',0)`,
		`INSERT INTO messages VALUES (5,'delegate','user',5,'Fix task delegated',NULL,'delegate',0)`,
		`INSERT INTO messages VALUES (6,'pointer','user',6,'Fix task pointer',NULL,'pointer',0)`,
		`INSERT INTO messages VALUES (7,'orphan','user',7,'Fix task orphan',NULL,'orphan',0)`,
		`INSERT INTO messages VALUES (8,'config','user',8,'Fix task config',NULL,'config',0)`,
		`INSERT INTO messages VALUES (9,'origin','user',9,'Fix task origin',NULL,'origin',0)`,
		`INSERT INTO messages VALUES (10,'grandchild','user',10,'[System:] Fix task synthetic',NULL,'synthetic',0)`,
		`INSERT INTO messages VALUES (11,'grandchild','user',11,'Fix task notification','notification','notification',0)`,
		`INSERT INTO messages VALUES (12,'grandchild','user',12,'Fix task relay','relay','relay',0)`,
		`INSERT INTO messages VALUES (13,'grandchild','user',13,'Fix task summary',NULL,'summary',1)`,
		`INSERT INTO messages VALUES (14,'grandchild','user',14,'Fix task unapproved',NULL,'unapproved',0)`,
		`INSERT INTO messages VALUES (15,'root','user',15,'Fix task root',NULL,'same',0)`,
		`INSERT INTO messages VALUES (16,'branch','user',16,'Fix task branch',NULL,'branch',0)`,
		`INSERT INTO messages VALUES (17,'reset','user',17,'Fix task reset',NULL,'reset',0)`,
		`INSERT INTO messages VALUES (18,'uncurated-root','user',18,'Fix task original',NULL,'inherited',0)`,
		`INSERT INTO messages VALUES (19,'uncurated-child','user',19,'Fix task original',NULL,'inherited',0)`,
		`INSERT INTO messages VALUES (20,'child','user',20,'Fix task unknown UID',NULL,NULL,0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ordinary, err := ReadLocalHermesDirectText(context.Background(), path, "task")
	if err != nil || len(ordinary) != 20 || ordinary[0].IndependentHuman || ordinary[2].IndependentHuman {
		t.Fatalf("uncurated local TUI: rows=%d err=%v", len(ordinary), err)
	}
	approved := map[int64]bool{}
	for id := int64(1); id <= 13; id++ {
		approved[id] = true
	}
	approved[15] = true
	approved[16], approved[17], approved[19] = true, true, true
	approved[20] = true
	rows, err := ReadLocalHermesDirectTextCurated(context.Background(), path, approved, "task")
	if err != nil || len(rows) != 20 {
		t.Fatalf("curated read: rows=%d err=%v", len(rows), err)
	}
	for _, id := range []int{1, 3, 4} {
		if r := rows[id-1]; !r.IndependentHuman || r.Classification != "curated_direct" || r.Snippet == "" {
			t.Errorf("attested direct row %d: %+v", id, r)
		}
	}
	for _, id := range []int{2, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20} {
		if r := rows[id-1]; r.IndependentHuman || r.Snippet != "" {
			t.Errorf("excluded row %d: %+v", id, r)
		}
	}
	if rows[1].Classification != "copy" || rows[14].Classification != "copy" || rows[5].Classification != "unresolved_parent" || rows[6].Classification != "missing_parent" {
		t.Errorf("lineage rejection or UID suppression: %s %s %s %s", rows[1].Classification, rows[14].Classification, rows[5].Classification, rows[6].Classification)
	}
	if rows[18].Classification != "copy" {
		t.Errorf("approved child inherited UID from unapproved root: %s", rows[18].Classification)
	}
}

func TestCuratedHermesReaderRequiresSealedSQLite(t *testing.T) {
	db, path := hermesTextFixture(t)
	if _, err := db.Exec(`INSERT INTO sessions VALUES ('root','cli','cli',NULL,NULL,NULL,NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages VALUES (1,'root','user',1,'Review task',NULL,'uid',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=DELETE"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+"-wal", []byte("unverified sidecar"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLocalHermesDirectTextCurated(context.Background(), path, map[int64]bool{1: true}, "task"); err == nil || strings.Contains(err.Error(), path) {
		t.Fatalf("curated reader must reject sidecars without leaking the path: %v", err)
	}
	if err := os.Remove(path + "-wal"); err != nil {
		t.Fatal(err)
	}
	if rows, err := ReadLocalHermesDirectTextCurated(context.Background(), path, map[int64]bool{1: true}, "task"); err != nil || len(rows) != 1 || !rows[0].IndependentHuman {
		t.Fatalf("sealed curated reader rejected: rows=%d err=%v", len(rows), err)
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
	if err := db.Close(); err != nil {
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
