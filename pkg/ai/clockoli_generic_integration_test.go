//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func genericDB(t *testing.T, path, schema string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = db.Exec(schema)
	require.NoError(t, db.Close())
	require.NoError(t, err)
}

// These are isolated routing fixtures. A common record checks the real
// plugin's discovery/configuration, not historical support for every version.
func TestGenericClockoliProviders(t *testing.T) {
	home := genericHome(t)
	direct := `{"role":"user","content":"review","timestamp":1700000000}`
	wire := `{"timestamp":1700000000,"message":{"type":"TurnBegin","payload":{"user_input":"review"}}}`
	files := map[string][2]string{
		"cline-cli":    {".cline/data/sessions/a.messages.json", `{"messages":[` + direct + `]}`},
		"codebuff":     {".config/manicode/a/chat-messages.json", "[" + direct + "]"},
		"codewhale":    {".codewhale/sessions/a.json", direct},
		"cursor-agent": {".cursor/projects/demo/agent-transcripts/a.txt", "user:\n<user_query>review</user_query>\nA:\nsecret"},
		"devin":        {".local/share/devin/transcripts/a.json", `{"steps":[` + direct + `]}`},
		"droid":        {".factory/sessions/a.jsonl", direct},
		"ibm-bob":      {filepath.Join(ibmBobRoots(home)[0], "a", "ui_messages.json"), "[" + direct + "]"},
		"kilo-code":    {filepath.Join(vscodeExtensionTaskRoots(home, "kilocode.kilo-code")[0], "a", "ui_messages.json"), "[" + direct + "]"},
		"kimi":         {".kimi/sessions/a/wire.jsonl", wire},
		"kimi-code":    {".kimi-code/a/wire.jsonl", wire},
		"lingtai-tui":  {".lingtai/a/token_ledger.jsonl", direct},
		"mistral-vibe": {".vibe/logs/session/a/messages.jsonl", direct},
		"mux":          {".mux/sessions/a/chat.jsonl", direct},
		"omp":          {".omp/agent/sessions/a.jsonl", direct},
		"open-design":  {filepath.Join(openDesignRoot(home), "a", "events.jsonl"), direct},
		"quickdesk":    {".quickwork/a.jsonl", direct},
		"zerostack":    {filepath.Join(dataHome(home), "zerostack", "sessions", "a.json"), `{"messages":[` + direct + `]}`},
	}
	for _, f := range files {
		path := f[0]
		if !filepath.IsAbs(path) {
			path = filepath.Join(home, path)
		}
		genericFixture(t, "", path, f[1]+"\n")
	}
	for _, path := range []string{filepath.Join(dataHome(home), "crush", "a.db"), warpDBPath(home), zedDBPath(home)} {
		genericDB(t, path, `CREATE TABLE messages(id TEXT PRIMARY KEY,role TEXT,content TEXT,timestamp INTEGER) WITHOUT ROWID;
  INSERT INTO messages VALUES ('a','user','review',1700000000)`)
	}
	genericDB(t, filepath.Join(home, ".forge", ".forge.db"), `CREATE TABLE conversations(conversation_id TEXT,updated_at INTEGER,context TEXT);
 INSERT INTO conversations VALUES ('s',1700000000,'{"messages":[{"message":{"text":{"role":"User","content":"review"}}},{"message":{"text":{"role":"Assistant","content":"do not include"}},"usage":{"prompt_tokens":{"actual":100},"cached_tokens":{"actual":5}}}]}')`)
	genericDB(t, filepath.Join(home, ".zcode", "cli", "db", "db.sqlite"), `CREATE TABLE session(id TEXT,directory TEXT);
 CREATE TABLE message(id TEXT PRIMARY KEY,session_id TEXT,time_created INTEGER,time_updated INTEGER,data TEXT);
 CREATE TABLE part(id TEXT PRIMARY KEY,session_id TEXT,message_id TEXT,time_created INTEGER,time_updated INTEGER,data TEXT);
 INSERT INTO message VALUES ('a','s',1700000000000,1700000000000,'{"role":"user"}'),('b','s',1700000001000,1700000001000,'{"role":"assistant","tokens":{"input":100,"cache":{"read":5},"output":25}}');
 INSERT INTO part VALUES ('ok','s','a',1700000000000,1700000000000,'{"type":"text","text":"review"}'),
 ('bad','s','a',1700000000000,1700000000000,'{"type":"text","synthetic":true,"text":"synthetic"}'),
 ('out','s','b',1700000000000,1700000000000,'{"type":"text","text":"assistant"}');`)
	require.Len(t, GenericAgents(), 22)
	for _, name := range GenericAgents() {
		t.Run(name, func(t *testing.T) {
			ev, r := readGenericFixture(t, name, time.Time{})
			require.Equal(t, 1, r.Sources)
			require.Equal(t, 1, r.Instructions)
			var prompts []string
			for _, e := range ev {
				require.Equal(t, name, e.Source.Harness)
				if e.Text != "" {
					prompts = append(prompts, e.Text)
				}
				if name == "forge" {
					require.True(t, e.ContainerTime)
					if e.Record.Usage != nil {
						require.True(t, e.InputIncludesCache)
						require.EqualValues(t, 100, *e.Record.Usage.Input)
					}
				}
				if name == "zcode" && e.Record.Usage != nil {
					require.EqualValues(t, 95, *e.Record.Usage.Input)
					require.EqualValues(t, 5, *e.Record.Usage.CachedInput)
				}
			}
			if name == "forge" || name == "zcode" {
				require.Equal(t, 1, r.UsageRecords)
			}
			require.Equal(t, []string{"review"}, prompts)
			again, _ := readGenericFixture(t, name, time.Time{})
			require.Equal(t, ev, again)
		})
	}
	require.NoDirExists(t, filepath.Join(home, ".wakatime"))
}

func TestGenericClockoliMixedAndFiltered(t *testing.T) {
	home := genericHome(t)
	path := filepath.Join(home, ".cursor", "ai-tracking", "ai-code-tracking.db")
	genericDB(t, path, `CREATE TABLE tracked_file_content(role TEXT,content TEXT);
 INSERT INTO tracked_file_content VALUES ('user','never select');
 CREATE TABLE ai_code_hashes(fileName TEXT,conversationId TEXT,timestamp INTEGER);
 INSERT INTO ai_code_hashes VALUES ('ok','s',1700000000000),('old','s',1500000000000)`)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	genericFixture(t, home, ".cursor/projects/p/agent-transcripts/a.jsonl", `{"role":"user","content":"yes","timestamp":1700000000}`+"\n")
	events, r := readGenericFixture(t, "cursor-agent", time.Unix(1699000000, 0))
	require.Len(t, events, 2)
	require.Equal(t, 2, r.Sources)
	require.Equal(t, "yes", events[0].Text)
	require.Equal(t, "ok", events[1].File)
	require.Equal(t, "ai_code_hashes", events[1].Table)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
