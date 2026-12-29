package clockoli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/attributionsource"
	_ "modernc.org/sqlite"
)

func TestPortPreparePassesCohortStartToNativeStages(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, value string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := filepath.Join(root, "native.sqlite")
	native, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE TABLE session(id TEXT); CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,data TEXT); CREATE TABLE part(id TEXT,message_id TEXT,session_id TEXT,data TEXT,time_created INTEGER)`,
		`INSERT INTO session VALUES('s'); INSERT INTO message VALUES('old','s',1795996800000,'{"role":"user"}'); INSERT INTO message VALUES('new','s',1796169600000,'{"role":"user"}')`,
		`INSERT INTO part VALUES('p0','old','s','{"type":"text","text":"OLD_COHORT_CANARY synthetic"}',1795996800000); INSERT INTO part VALUES('p1','new','s','{"type":"text","text":"Fix synthetic widget issue 42"}',1796169600000)`,
	} {
		if _, err := native.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := native.Close(); err != nil {
		t.Fatal(err)
	}
	inventory, err := json.Marshal(map[string]attributionsource.Entry{"O1": {Agent: "opencode", NativeSessionID: "s", SourcePath: path}})
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "prepared")
	var stdout, stderr bytes.Buffer
	code := runAttributionPortPrepare([]string{
		"--source-map", put("map.json", string(inventory)),
		"--identity-key", put("identity.key", "synthetic-identity-key"),
		"--alias-key", put("alias.key", "synthetic-alias-key"),
		"--manifest", put("manifest.json", `{"tasks":{"T1":{"url":"https://github.com/Team/Repo/issues/42","titles":["Fix synthetic widget issue 42"],"intervals":[{"start":"2026-12-01T00:00:00Z","end":"2026-12-04T00:00:00Z"}]}}}`),
		"--graph", put("graph.json", `{"nodes":[],"edges":[]}`),
		"--output", out,
		"--cohort-start-utc", "2026-12-01T00:00:00Z",
		"--cutoff-utc", "2026-12-04T00:00:00Z",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("port-prepare code=%d stderr=%q", code, stderr.String())
	}
	for _, table := range []struct{ file, query string }{
		{"index.sqlite", "SELECT request FROM segments"},
		{"segments.sqlite", "SELECT chunks_json FROM segments"},
		{"activity.sqlite", "SELECT chunks_json FROM activities"},
	} {
		db, err := sql.Open("sqlite", filepath.Join(out, table.file))
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query(table.query)
		if err != nil {
			t.Fatal(err)
		}
		var count int
		for rows.Next() {
			var text string
			if err := rows.Scan(&text); err != nil {
				t.Fatal(err)
			}
			if bytes.Contains([]byte(text), []byte("OLD_COHORT_CANARY")) {
				t.Fatal("pre-window direct-user text entered a native preparation stage")
			}
			count++
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		db.Close()
		if count != 1 {
			t.Fatalf("%s selected %d requests, want one in-window", table.file, count)
		}
	}
	wire, err := os.ReadFile(filepath.Join(out, "batch", "provider-wire-stdin.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(wire, []byte("OLD_COHORT_CANARY")) {
		t.Fatal("pre-window direct-user text entered provider batch")
	}
}
