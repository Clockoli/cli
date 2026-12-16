package clockoli

import (
	"bytes"
	"crypto/md5"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	store "github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/pkg/ai"
)

func denseGrants(home string) []ai.GenericGrant {
	p := filepath.Join(home, "project")
	return []ai.GenericGrant{{Provider: "kimi", Root: filepath.Join(home, "wire"), Project: p}, {Provider: "crush", Root: filepath.Join(p, ".crush"), Project: p}}
}
func denseWire(home string, n int) string {
	k := denseGrants(home)[0]
	return filepath.Join(k.Root, "sessions", fmt.Sprintf("%x", md5.Sum([]byte(k.Project))), fmt.Sprintf("s-%03d", n), "wire.jsonl")
}
func denseFixture(t *testing.T, home string, count int) {
	grants := denseGrants(home)
	k, c := grants[0], grants[1]
	gfile(t, filepath.Join(k.Project, ".git", "config"), "[remote \"origin\"]\n url = git@github.com:example/delta.git\n")
	gfile(t, filepath.Join(k.Root, "kimi.json"), fmt.Sprintf(`{"work_dirs":[{"path":%s}]}`, gjson(k.Project)))
	gcheck(t, os.MkdirAll(c.Root, 0700))
	db, e := sql.Open("sqlite", filepath.Join(c.Root, "crush.db"))
	gcheck(t, e)
	t.Cleanup(func() { db.Close() })
	_, e = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;
 CREATE TABLE sessions(id text primary key,parent_session_id text,channel text);
 CREATE TABLE messages(id text primary key,session_id text,role text,created_at integer,model text,parts text,is_summary_message integer);
 INSERT INTO sessions VALUES ('parent',NULL,NULL),('worker','parent',NULL);`)
	gcheck(t, e)
	tx, e := db.Begin()
	gcheck(t, e)
	for i := 0; i < 998; i++ {
		_, e = tx.Exec(`insert into messages values(?,?,?, ?,?,?,0)`, fmt.Sprint(i), []string{"parent", "worker"}[i%2], []string{"assistant", "user", "assistant"}[i%3], gstamp(2, 1)+int64(i), fmt.Sprintf("model-%d", i%3), `[{"type":"text","data":{"text":"Retry after reconnect."}}]`)
		gcheck(t, e)
	}
	gcheck(t, tx.Commit())
	var hist strings.Builder
	for j := 0; j < 100; j++ {
		var w strings.Builder
		at := gtime().Unix() - 100000 + int64(j)
		w.WriteString(`{"type":"metadata","protocol_version":"1.10"}` + "\n")
		limit := (count - 1000) / 100
		for i := 1; i < limit; i++ {
			ts := at + int64(i)
			switch {
			case i%250 == 1 && i+1 < limit:
				text := fmt.Sprintf("Check webhook retry after worker crash for shard %d job %d.", j, i)
				if i == 1 {
					text = fmt.Sprintf("Review https://github.com/example/delta/issues/303 for shard %d", j)
				}
				if i > 1 && i%500 == 1 {
					text = "Continue."
				}
				fmt.Fprintf(&hist, `{"content":%s}`+"\n", gjson(text))
				fmt.Fprintf(&w, `{"timestamp":%d,"message":{"type":"TurnBegin","payload":{"user_input":%s}}}`+"\n", ts, gjson(text))
			case i == limit-1 || i%250 == 0:
				fmt.Fprintf(&w, `{"timestamp":%d,"message":{"type":"TurnEnd"}}`+"\n", ts)
			case i%37 == 2:
				fmt.Fprintf(&w, `{"timestamp":%d,"message":{"type":"StatusUpdate","payload":{"message_id":"%d-%d","token_usage":{"input_other":%d,"input_cache_read":320,"output":18}}}}`+"\n", ts, j, i, 15+i%10)
			case i%7 == 0:
				fmt.Fprintf(&w, `{"timestamp":%d,"message":{"type":"ToolResult","payload":{"tool_call_id":"read-%d-%d","return_value":{"output":[{"type":"text","text":"parsed %d rows"}]}}}}`+"\n", ts, j, i, i+1)
			default:
				fmt.Fprintf(&w, `{"timestamp":%d,"message":{"type":"ContentPart","payload":{"type":"text","text":"inspect retry %x-%x"}}}`+"\n", ts, j, i)
			}
		}
		gfile(t, denseWire(home, j), w.String())
	}
	gfile(t, filepath.Join(k.Root, "user-history", fmt.Sprintf("%x.jsonl", md5.Sum([]byte(k.Project)))), hist.String())
}

func TestDenseChild(t *testing.T) {
	home := os.Getenv("CLOCKOLI_SYNTHETIC_DENSE_CHILD")
	if home == "" {
		t.Skip("invoked by synthetic benchmark")
	}
	state := filepath.Join(home, "store")
	ctx := t.Context()
	begin := time.Now()
	s, e := store.Open(ctx, store.Options{ConfigDir: state})
	gcheck(t, e)
	review := os.Getenv("CLOCKOLI_DENSE_MODE") == "full"
	stats, items, e := activitycollect.CollectGeneric(ctx, s, denseGrants(home), review)
	if e != nil {
		t.Log(stats.Sources)
	}
	gcheck(t, e)
	collected := time.Since(begin)
	g := genericReview{adjacent: true}
	var ret struct {
		Seconds float64 `json:"build_seconds"`
	}
	if review {
		root := t.TempDir()
		gcheck(t, g.run(ctx, s, gCatalog(), items, gtime(), root))
		b, e := os.ReadFile(filepath.Join(root, "offline", "retrieval-frozen-v2.json"))
		gcheck(t, e)
		gcheck(t, json.Unmarshal(b, &ret))
		if g.CalendarRequests != 100 || g.Linked != 100 {
			t.Fatal("resource loss", g.CalendarRequests, g.Linked)
		}
	}
	gcheck(t, s.Close())
	elapsed := time.Since(begin)
	st, e := os.Stat(filepath.Join(state, "activity.sqlite"))
	gcheck(t, e)
	fmt.Printf("measurement %d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d\n", elapsed.Milliseconds(), collected.Milliseconds(), stats.HashedBytes, stats.Decoded, stats.Observations, stats.IndexTime.Milliseconds(), g.segmentation.Milliseconds(), g.indexing.Milliseconds(), int64(ret.Seconds*1000+.5), g.preparation.Milliseconds()-int64(ret.Seconds*1000+.5), g.projection.Milliseconds(), st.Size(), g.Eligible, g.Pending, g.Linked, g.Reused)
}

func TestDenseNative(t *testing.T) {
	if os.Getenv("CLOCKOLI_DENSE") != "synthetic" {
		t.Skip("opt-in dense synthetic benchmark")
	}
	exe, e := os.Executable()
	gcheck(t, e)
	for _, count := range []int{10000, 100000, 500000} {
		for _, mode := range []string{"collect", "full"} {
			home, e := filepath.EvalSymlinks(t.TempDir())
			gcheck(t, e)
			denseFixture(t, home, count)
			for j, stage := range []string{"cold", "unchanged", "append", "burst", "edit", "restart"} {
				if j == 2 || j == 3 {
					for n := 0; n < 1+9*(j-2); n++ {
						f, e := os.OpenFile(denseWire(home, n), os.O_APPEND|os.O_WRONLY, 0)
						gcheck(t, e)
						_, e = fmt.Fprintf(f, `{"timestamp":%d,"message":{"type":"TurnBegin","payload":{"user_input":"Continue."}}}
{"timestamp":%d,"message":{"type":"TurnEnd"}}
`, gtime().Unix()-100+int64(j*5), gtime().Unix()-98+int64(j*5))
						gcheck(t, e)
						gcheck(t, f.Close())
					}
				}
				if stage == "edit" {
					path := denseWire(home, 0)
					b, e := os.ReadFile(path)
					gcheck(t, e)
					changed := bytes.Replace(b, []byte(`"output":18`), []byte(`"output":25`), 1)
					if bytes.Equal(changed, b) {
						t.Fatal("missing usage")
					}
					gcheck(t, os.WriteFile(path, changed, 0600))
					db, e := sql.Open("sqlite", filepath.Join(denseGrants(home)[1].Root, "crush.db"))
					gcheck(t, e)
					_, e = db.Exec("update messages set model='revision' where id='1';delete from messages where id='2'")
					gcheck(t, e)
					gcheck(t, db.Close())
				}
				argv := []string{exe, "-test.run=^TestDenseChild$"}
				if runtime.GOOS == "darwin" {
					argv = append([]string{"/usr/bin/time", "-l"}, argv...)
				}
				cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
				cmd.Env = append(os.Environ(), "CLOCKOLI_SYNTHETIC_DENSE_CHILD="+home, "CLOCKOLI_DENSE_MODE="+mode)
				b, e := cmd.CombinedOutput()
				if e != nil {
					t.Fatalf("stage %d/%s/%s %s", count, mode, stage, b)
				}
				var rss int64
				var line string
				for _, s := range strings.Split(string(b), "\n") {
					if strings.Contains(s, "maximum resident set size") {
						fmt.Sscan(s, &rss)
					}
					if strings.HasPrefix(s, "measurement ") {
						line = strings.TrimPrefix(s, "measurement ")
					}
				}
				if line == "" {
					t.Fatal("missing measurement")
				}
				fmt.Printf("dense %d,%s,%s,%d,%d,%s\n", count, mode, stage, (cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()).Milliseconds(), rss, line)
			}
		}
	}
}

// Separate input verification from discovery, ledger reads and indexing.
// The timed loop uses complete cursors obtained from the native parser.
func TestDenseFingerprintCost(t *testing.T) {
	if os.Getenv("CLOCKOLI_DENSE") != "synthetic" {
		t.Skip("opt-in dense synthetic benchmark")
	}
	for _, count := range []int{10000, 100000, 500000} {
		home, e := filepath.EvalSymlinks(t.TempDir())
		gcheck(t, e)
		denseFixture(t, home, count)
		var sources []ai.GenericSource
		var cursors []ai.ClockoliJSONLCursor
		for _, grant := range denseGrants(home) {
			list, e := ai.DiscoverGeneric(grant)
			gcheck(t, e)
			for _, src := range list {
				first, e := src.Read(t.Context(), ai.ClockoliJSONLCursor{})
				gcheck(t, e)
				sources = append(sources, src)
				cursors = append(cursors, first.Cursor)
			}
		}
		for run := 0; run < 3; run++ {
			var hashed int64
			begin := time.Now()
			for i, src := range sources {
				read, e := src.Read(t.Context(), cursors[i])
				gcheck(t, e)
				if !read.Unchanged || read.Records != 0 {
					t.Fatal("unchanged source decoded")
				}
				hashed += read.HashedBytes
			}
			t.Logf("records=%d check=%d hash_bytes=%d us=%d", count, run, hashed, time.Since(begin).Microseconds())
		}
	}
}
