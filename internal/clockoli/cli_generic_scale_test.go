package clockoli

import (
	"bytes"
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
	"github.com/Clockoli/cli/pkg/ai"
)

// The opt-in scale test measures a fresh process on every pass. No live
// configuration, agent histories or provider executable are needed.
func TestGenericScale(t *testing.T) {
	bin := os.Getenv("CLOCKOLI_SCALE_BINARY")
	if bin == "" {
		t.Skip("set CLOCKOLI_SCALE_BINARY to a local test build")
	}
	if !filepath.IsAbs(bin) {
		t.Fatal("absolute test binary required")
	}
	for _, size := range []int{10, 100, 128} {
		for idx, agent := range []string{"kimi", "kilocode", "crush"} {
			t.Run(fmt.Sprintf("%s-%d", agent, size), func(t *testing.T) {
				home, e := filepath.EvalSymlinks(t.TempDir())
				gcheck(t, e)
				g := gInputs(t, home)[idx]
				list, e := ai.DiscoverGeneric(g)
				gcheck(t, e)
				_, _, path := list[0].Location()
				file := filepath.Join(home, "grants")
				state := filepath.Join(home, "offline")
				gfile(t, file, gjson([]ai.GenericGrant{g}))
				var db *sql.DB
				var edit int64
				if idx == 2 {
					db, e = sql.Open("sqlite", path)
					gcheck(t, e)
					defer db.Close()
					_, e = db.Exec("CREATE TABLE files(id integer primary key,body blob)")
					gcheck(t, e)
					tx, e := db.Begin()
					gcheck(t, e)
					for i := 0; i < size*16; i++ {
						_, e = tx.Exec("INSERT INTO files(body) VALUES(zeroblob(65536))")
						gcheck(t, e)
					}
					gcheck(t, tx.Commit())
					_, e = db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
					gcheck(t, e)
				} else {
					f, e := os.OpenFile(path, os.O_RDWR, 0)
					gcheck(t, e)
					end, e := f.Seek(0, 2)
					gcheck(t, e)
					filler := strings.Repeat("z", 65536)
					row := `{"timestamp":1776162410,"message":{"type":"ToolResult","payload":{"content":"` + filler + `"}}}` + "\n"
					if idx == 1 {
						_, e = f.Seek(-1, 2)
						gcheck(t, e)
						row = `,{"type":"say","say":"tool","text":"` + filler + `"}`
					}
					edit = end + 500
					for i := 0; i < size*16; i++ {
						_, e = f.WriteString(row)
						gcheck(t, e)
					}
					if idx == 1 {
						_, e = f.WriteString("]")
						gcheck(t, e)
					}
					gcheck(t, f.Close())
				}
				for stage, name := range []string{"cold", "restart", "unchanged", "append", "history"} {
					if stage >= 3 {
						if idx == 2 {
							stmt := `INSERT INTO messages VALUES('extra','s','assistant',1776162500,NULL,'[]',0)`
							if stage == 4 {
								stmt = `UPDATE messages SET model='fixture' WHERE id='1'`
							}
							_, e = db.Exec(stmt)
							gcheck(t, e)
						} else {
							f, e := os.OpenFile(path, os.O_RDWR, 0)
							gcheck(t, e)
							if stage == 4 {
								_, e = f.WriteAt([]byte("q"), edit)
							} else if idx == 1 {
								_, e = f.Seek(-1, 2)
								gcheck(t, e)
								_, e = f.WriteString(`,{"type":"say","say":"user_feedback","ts":1776162500000,"text":"another request"}]`)
							} else {
								_, e = f.Seek(0, 2)
								gcheck(t, e)
								_, e = f.WriteString(`{"timestamp":1776162500,"message":{"type":"TurnBegin","payload":{"user_input":"another request"}}}` + "\n")
							}
							gcheck(t, e)
							gcheck(t, f.Close())
						}
					}
					argv := []string{bin, "generic", "collect", "--grants", file, "--state", state}
					if runtime.GOOS == "darwin" {
						argv = append([]string{"/usr/bin/time", "-l"}, argv...)
					}
					cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
					var diag bytes.Buffer
					cmd.Stderr = &diag
					before := time.Now()
					b, e := cmd.Output()
					elapsed := time.Since(before)
					gcheck(t, e)
					var report struct{ Collection activitycollect.GenericStats }
					gcheck(t, json.Unmarshal(b, &report))
					s := report.Collection
					var rss int64
					for _, line := range strings.Split(diag.String(), "\n") {
						if strings.Contains(line, "maximum resident set size") {
							fmt.Sscan(line, &rss)
						}
					}
					st, e := os.Stat(filepath.Join(state, "store", "activity.sqlite"))
					gcheck(t, e)
					cpu := cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
					t.Logf("%s %d %s wall=%d cpu=%d rss=%d hash=%d rows=%d obs=%d usage=%d db=%d", agent, size, name, elapsed.Milliseconds(), cpu.Milliseconds(), rss, s.HashedBytes, s.Decoded, s.Observations, s.Usage, st.Size())
					if stage == 1 || stage == 2 {
						if s.Unchanged != 1 || s.Decoded != 0 || s.Observations != 0 {
							t.Fatal("unexpected replay")
						}
					} else if s.Decoded == 0 {
						t.Fatal("missed revision")
					}
				}
			})
		}
	}
}
