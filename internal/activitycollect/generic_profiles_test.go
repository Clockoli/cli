package activitycollect

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	store "github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

// Field-level examples, not claims about installed providers. The original
// three grants, including their auxiliary origin files, are in TestNativeGenericRestart.
func TestGenericAdditionalRoutes(t *testing.T) {
	const chat = `{"session_id":"s","role":"user","timestamp":1776162400000,"content":"review"}`
	const doc = `{"id":"s","updated_at":"2026-04-14T10:00:00Z","model":"example","total_input_tokens":80,"total_output_tokens":24,"messages":[{"role":"user","content":"review"}]}`
	const db = `CREATE TABLE messages(session_id TEXT, role TEXT, content TEXT, timestamp INTEGER);
 INSERT INTO messages VALUES('s','user','review',1776162400000);`
	const header = `{"type":"session","id":"s"}
{"type":"message","id":"a","message":{"role":"user","content":"review"}}
`
	tests := []struct {
		name, file, data string
		total            int64
	}{
		{"droid", "x.jsonl", header + `{"type":"message","id":"b","message":{"role":"assistant","model":"example","usage":{"input_tokens":120,"cache_read_input_tokens":20,"cache_creation_input_tokens":5,"output_tokens":30}}}`, 175},
		{"omp", "x.jsonl", header + `{"type":"message","id":"b","message":{"role":"assistant","model":"example","usage":{"input":10,"cacheRead":2,"cacheWrite":1,"output":4,"totalTokens":17}}}`, 17},
		{"cline-cli", "s.messages.json", `{"session_id":"s","agent":"lead","messages":[{"role":"user","content":"review","id":"a"},{"role":"assistant","id":"b","modelInfo":{"id":"example"},"metrics":{"inputTokens":10,"outputTokens":4,"reasoningTokenCount":1}}]}`, 15},
		{"devin", "s.json", `{"session_id":"s","steps":[{"role":"user","content":"review"}]}`, 0},
		{"cursor-agent", "x.jsonl", chat, 0},
		{"cursor-agent", "ai-code-tracking.db", `CREATE TABLE ai_code_hashes(conversationId TEXT,hash TEXT,model TEXT,timestamp INTEGER); INSERT INTO ai_code_hashes VALUES('s','a','example',1776162400000);`, 0},
		{"forge", ".forge.db", `CREATE TABLE conversations(conversation_id TEXT,context TEXT);
 INSERT INTO conversations VALUES('s','{"messages":[{"message":{"text":{"role":"User","content":"review"}}},{"message":{"text":{"role":"Assistant","model":"example"}},"usage":{"prompt_tokens":{"actual":100},"cached_tokens":{"actual":40},"completion_tokens":{"actual":25},"total_tokens":{"actual":125}}}]}');`, 125},
		{"mistral-vibe", "messages.jsonl", chat, 0},
		{"mistral-vibe", "meta.json", `{"session_id":"s","end_time":"2026-04-14T10:00:00Z","config":{"active_model":"example"},"stats":{"session_prompt_tokens":2000,"session_cached_tokens":400,"session_completion_tokens":3000}}`, 5000},
		{"codebuff", "chat-messages.json", `[{"variant":"user","id":"m","content":"review"}]`, 0},
		{"codewhale", "x.json", doc, 104},
		{"zerostack", "x.json", doc, 104},
		{"ibm-bob", "ui_messages.json", `[{"ts":1776162400000,"say":"text","text":"review"},{"ts":1776162402000,"say":"api_req_started","text":"{\"tokensIn\":10,\"tokensOut\":4}"}]`, 14},
		{"kimi-code", "wire.jsonl", `{"timestamp":1776162400,"message":{"type":"TurnBegin","payload":{"user_input":"review"}}}
{"timestamp":1776162402,"message":{"type":"StatusUpdate","payload":{"message_id":"step","token_usage":{"input_other":50,"input_cache_read":3,"output":6}}}}
{"timestamp":1776162405,"message":{"type":"TurnEnd","payload":{}}}`, 59},
		{"lingtai-tui", "token_ledger.jsonl", `{"session_id":"s","model":"example","timestamp":1776162400000,"input_tokens":5,"output_tokens":4}`, 9},
		{"mux", "chat.jsonl", chat, 0},
		{"open-design", "events.jsonl", chat, 0},
		{"quickdesk", "x.jsonl", chat, 0}, {"quickdesk", "messages.db", db, 0},
		{"warp", "warp.sqlite", db, 0}, {"zed", "threads.db", db, 0},
		{"zcode", "db.sqlite", `CREATE TABLE session(id TEXT,directory TEXT);
 CREATE TABLE message(id TEXT,session_id TEXT,time_created INTEGER,time_updated INTEGER,data TEXT);
 CREATE TABLE part(id TEXT,session_id TEXT,message_id TEXT,time_created INTEGER,time_updated INTEGER,data TEXT);
 INSERT INTO message VALUES('m','s',1776162400000,0,'{"role":"user"}'),('a','s',1776162401000,0,'{"role":"assistant","modelID":"example","tokens":{"input":15,"output":4,"cache":{"read":5}}}');
 INSERT INTO part VALUES('p','s','m',1776162400000,0,'{"type":"text","text":"review"}'),('g','s','m',1776162400000,0,'{"type":"text","synthetic":true,"text":"ignore"}');`, 19},
	}
	unique := map[string]bool{}
	for _, tc := range tests {
		unique[tc.name] = true
		t.Run(tc.name+"/"+tc.file, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(home, "s")
			genericFile(t, filepath.Join(dir, ".git", "config"), "[remote \"origin\"]\n url = git@github.com:example/work.git\n")
			file := filepath.Join(dir, tc.file)
			write := func() {
				if strings.HasPrefix(tc.data, "CREATE") {
					con, err := sql.Open("sqlite", file)
					if err != nil {
						t.Fatal(err)
					}
					if _, err = con.Exec(tc.data); err != nil {
						t.Fatal(err)
					}
					if err = con.Close(); err != nil {
						t.Fatal(err)
					}
				} else {
					genericFile(t, file, tc.data+"\n")
				}
			}
			write()
			g := ai.GenericGrant{Provider: tc.name, Project: dir, Root: dir, Files: []string{tc.file}}
			sources, err := ai.DiscoverGeneric(g)
			if err != nil || len(sources) != 1 {
				t.Fatal("discovery", err)
			}
			read, err := sources[0].Read(t.Context(), ai.ClockoliJSONLCursor{})
			if err != nil {
				t.Fatal("read", err)
			}
			var total int64
			var texts, models int
			for _, r := range read.Events {
				if r.Invalid || r.Session != "s" || r.Capabilities().Human || r.Capabilities().Attribution {
					t.Fatal("invalid provenance")
				}
				if r.Text != "" {
					texts++
					if r.Text != "review" {
						t.Fatal("wrong text")
					}
				}
				if r.Model == "example" {
					models++
				}
				if r.Total != nil {
					total += *r.Total
				}
			}
			want := 1
			if tc.file == "meta.json" || tc.file == "ai-code-tracking.db" || tc.name == "lingtai-tui" {
				want = 0
			}
			if texts != want || total != tc.total || len(read.Events) == 0 || want == 0 && models == 0 {
				t.Fatalf("events %d text %d total %d model %d", len(read.Events), texts, total, models)
			}
			if tc.name == "kimi-code" && read.Events[0].End.Sub(read.Events[0].Start).Seconds() != 5 {
				t.Fatal("unpaired")
			}
			ctx := t.Context()
			run := func() GenericStats {
				s, e := store.Open(ctx, store.Options{ConfigDir: filepath.Join(home, "ledger")})
				if e != nil {
					t.Fatal(e)
				}
				defer s.Close()
				stats, rows, e := CollectGeneric(ctx, s, []ai.GenericGrant{g}, true)
				if e != nil || len(rows) != 0 || stats.Indexed != 0 {
					t.Fatal("unexpected admission", e)
				}
				sum, e := s.Summary(ctx)
				if e != nil || sum.UsageEvents > 1 {
					t.Fatal("duplicated usage", e)
				}
				return stats
			}
			if got := run(); got.Observations == 0 || tc.total > 0 && got.Usage != 1 {
				t.Fatal(got)
			}
			if got := run(); got.Unchanged != 1 || got.Usage != 0 {
				t.Fatal("replay", got)
			}
			if strings.HasSuffix(tc.file, ".jsonl") {
				extra := chat
				switch tc.name {
				case "droid", "omp":
					extra = `{"type":"message","id":"c","message":{"role":"user","content":"next"}}`
				case "kimi-code":
					extra = `{"timestamp":1776162410,"message":{"type":"TurnBegin","payload":{"user_input":"next"}}}`
				case "lingtai-tui":
					extra = `{"session_id":"s","model":"example","timestamp":1776162401000}`
				}
				f, e := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0600)
				if e != nil {
					t.Fatal(e)
				}
				if _, e = f.WriteString(extra + "\n"); e != nil {
					t.Fatal(e)
				}
				if e = f.Close(); e != nil {
					t.Fatal(e)
				}
				if got := run(); got.Appends != 1 || got.Decoded != 1 || got.Observations != 1 {
					t.Fatal("suffix", got.Appends, got.Decoded, got.Observations)
				}
			} else {
				if strings.HasPrefix(tc.data, "CREATE") {
					con, e := sql.Open("sqlite", file)
					if e != nil {
						t.Fatal(e)
					}
					if _, e = con.Exec("PRAGMA user_version=2"); e != nil {
						t.Fatal(e)
					}
					if e = con.Close(); e != nil {
						t.Fatal(e)
					}
				} else {
					genericFile(t, file, " "+tc.data+"\n")
				}
				if got := run(); got.Replacements != 1 {
					t.Fatal("mutable source", got.Replacements)
				}
			}
			if err = os.Rename(file, file+".backup"); err != nil {
				t.Fatal(err)
			}
			write()
			if got := run(); got.Replacements != 1 {
				t.Fatal("replacement", got)
			}
			if err = os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if got := run(); got.Sources != 0 {
				t.Fatal("deletion", got)
			}
		})
	}
	if len(unique)+3 != len(ai.GenericProviders()) {
		t.Fatal("missing route tests")
	}
}
