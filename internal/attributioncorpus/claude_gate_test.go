package attributioncorpus

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIndexedClaudeDelegatedAndInvalidIdentityFailClosed(t *testing.T) {
	for _, tc := range []struct{ name, extra string }{
		{"sidechain", `,"isSidechain":true`},
		{"agent", `,"agentId":"worker-1"`},
		{"session", `,"sessionId":"different"`},
		{"malformed", `,"message":{"content":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			line := `{"type":"user","timestamp":"2026-11-30T10:00:00Z","sessionId":"native","message":{"role":"user","content":"Fix alpha"}` + tc.extra + `}` + "\n"
			source := filepath.Join(dir, "source.jsonl")
			if err := os.WriteFile(source, []byte(line), 0600); err != nil {
				t.Fatal(err)
			}
			fp := sha256.Sum256([]byte(line))
			index := filepath.Join(dir, "index.sqlite")
			db, err := sql.Open("sqlite", index)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{"create table sources(source_id text,agent text,lineage_id text,repository text,branch text,source_fingerprint text)", "create table segments(segment_id text,source_id text,utc text,inherited_copy integer,request text)"} {
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			id := []byte("identity-test")
			eid := IdentityEvent(id, "claude", "Sclaude", "line:1")
			if _, err := db.Exec("insert into sources values(?,?,?,?,?,?)", "Sclaude", "claude", nil, "", "", hex.EncodeToString(fp[:])); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("insert into segments values(?,?,?,?,?)", eid, "Sclaude", "2026-11-30T10:00:00Z", 0, "Fix alpha"); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			inv, _ := json.Marshal(map[string]inventoryRow{"Sclaude": {Agent: "claude", SourcePath: source, NativeSessionID: "native"}})
			inventory := filepath.Join(dir, "inventory.json")
			if err := os.WriteFile(inventory, inv, 0600); err != nil {
				t.Fatal(err)
			}
			identity := filepath.Join(dir, "identity.key")
			alias := filepath.Join(dir, "alias.key")
			if err := os.WriteFile(identity, id, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(alias, []byte("alias-test"), 0600); err != nil {
				t.Fatal(err)
			}
			hermes := filepath.Join(dir, "hermes.sqlite")
			db, err = sql.Open("sqlite", hermes)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("create table sessions(id text,started_at real);create table messages(id integer,session_id text,timestamp real,content text,role text,display_kind text,_compressed_summary integer)"); err != nil {
				t.Fatal(err)
			}
			db.Close()
			out := filepath.Join(dir, "output.sqlite")
			_, err = BuildSealed(context.Background(), Config{SourceIndex: index, Inventory: inventory, HermesState: hermes, IdentityKey: identity, AliasKey: alias, Output: out, CutoffUTC: "2026-12-01T00:00:00Z"})
			if err == nil {
				t.Fatal("indexed invalid Claude line accepted")
			}
			if !strings.Contains(err.Error(), "indexed Claude") {
				t.Fatalf("unexpected rejection: %v", err)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("partial corpus retained: %v", err)
			}
		})
	}
}
