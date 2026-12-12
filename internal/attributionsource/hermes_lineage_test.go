package attributionsource

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// The shared ancestor started outside the cohort. Compression copies retain
// the native UID. Equal text with a new UID remains a separate instruction.
func TestHermesLineageWithoutMappedAncestor(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(map[bool]string{true: "live", false: "sealed"}[live], func(t *testing.T) {
			dir := t.TempDir()
			state := filepath.Join(dir, "state.sqlite")
			db, err := sql.Open("sqlite", state)
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.Exec(`
   CREATE TABLE sessions(id TEXT PRIMARY KEY,started_at REAL,ended_at REAL,title TEXT,cwd TEXT,git_repo_root TEXT,git_branch TEXT,parent_session_id TEXT);
   CREATE TABLE messages(id INTEGER PRIMARY KEY,session_id TEXT,timestamp REAL,content TEXT,message_uid TEXT,role TEXT,display_kind TEXT,_compressed_summary INTEGER);
   CREATE INDEX messages_session_date ON messages(session_id,timestamp);
   INSERT INTO sessions(id,started_at,parent_session_id) VALUES ('root',1795000000,NULL),('first',1796099000,'root'),('next',1796100000,'first'),('other',1796100000,NULL);
   INSERT INTO messages VALUES
   (1,'first',1796100001,'Review the implementation','a','user',NULL,0),
   (2,'next',1796100001,'Review the implementation','a','user',NULL,0),
   (3,'next',1796100002,'Review the implementation','b','user',NULL,0),
   (4,'other',1796100001,'Review the implementation','a','user',NULL,0);`)
			if err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			key := filepath.Join(dir, "key")
			if err = os.WriteFile(key, []byte("test-key"), 0600); err != nil {
				t.Fatal(err)
			}
			inventory := filepath.Join(dir, "map")
			if err = os.WriteFile(inventory, []byte(`{"A":{"agent":"hermes","native_session_id":"first"},"B":{"agent":"hermes","native_session_id":"next"},"C":{"agent":"hermes","native_session_id":"other"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			b := BuildSealed
			if live {
				b = Build
			}
			result, err := b(context.Background(), Config{SourceMap: inventory, IdentityKey: key, HermesState: state, HermesLive: live, Output: filepath.Join(dir, "index"), TitlesOutput: filepath.Join(dir, "titles"), CohortStartUTC: "2026-12-01T00:00:00Z", CutoffUTC: "2026-12-02T00:00:00Z"})
			if err != nil {
				t.Fatal(err)
			}
			if result.Counts["requests_hermes"] != 4 || result.Counts["inherited_hermes"] != 1 {
				t.Fatal(result.Counts)
			}
		})
	}
}
