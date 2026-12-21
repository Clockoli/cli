package clockoli

import (
	"crypto/md5"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ct "github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

// Independent scripts, one per native session. Same folder names, local
// session IDs and status IDs across repositories and producers on purpose.
// The fourth repository stays entirely outside development measurements.
var studies = []struct {
	repo    string
	titles  [6]string
	scripts [3]string
}{
	{"ferry", [6]string{"Restore interrupted multipart uploads", "Preserve modification times in download mirror", "Retry expired upload credentials", "Export transfer history as CSV", "Bound parallel download slots", "Report stale upload locks"}, [3]string{
		`Implement https://github.com/sample/ferry/issues/81
Continue.
Repair the multipart uploads after the laptop sleeps.
Resume a partial transfer without resending all parts.
Keep local modification times when I mirror downloads.
Can you cover daylight saving as well?
Switch to https://github.com/sample/ferry/issues/83
Retry expired upload credentials without opening a dialog.
Продолжай.
Investigate stale upload locks in my personal project local-orchid.
What did we decide?
Give transfer history a CSV export.
Include failed transfers too.
Limit the number of parallel download slots.
Run tests.`,
		`Review https://github.com/sample/ferry/issues/86
Find stale upload locks left by a process crash.
List those locks on startup.
Switch to preserving modification times in the download mirror.
Run tests.
Now implement https://github.com/sample/ferry/issues/85
Try again.
Set a ceiling on concurrent downloads.
Повтори загрузку после истечения ключа доступа.
Refresh expired upload credentials and retry once.
Fix it.
Make the CSV transfer history export quote commas.
Use UTF-8 there.
Build a mirror for my personal repository local-orchid.
Which approach?`,
		`Fix https://github.com/sample/ferry/issues/84
Export transfer history as CSV and open it in Excel.
Include the exit code.
Detect stale upload locks before the watchdog starts.
Продолжай.
Приостанови параллельную загрузку при превышении лимита.
Bound parallel download slots globally.
Yes.
Review interrupted multipart uploads.
Exercise resume on a broken connection.
Change download mirror to preserve modification times.
Use a filesystem with low timestamp resolution.
Retry uploads if credentials expire.
Debug uploads in my personal project local-orchid.
Maybe tomorrow?`}},
	{"loom", [6]string{"Hide deactivated members in directory search", "Index accented names in directory search", "Retain invite expiry on resend", "Audit revoked administrator grants", "Throttle invitation retries", "Fix duplicate member CSV headers"}, [3]string{
		`Fix https://github.com/sample/loom/issues/82
Keep accented names searchable in the directory.
Check São Paulo too.
Hide deactivated members in directory search.
Continue.
Support deactivated members in my private app local-orchid.
Turn on the audit of revoked administrator grants.
Who removed that access?
Throttle invitation retries when mail is down.
Прогони тесты.
Do not reset invite expiry on resend.
Use a frozen clock for the check.
Remove duplicate member CSV headers.
Test two concatenated files.
Do we need both?`,
		`Make directory search hide deactivated members.
Run tests.
Keep directory search fast for accented names.
Continue.
Implement https://github.com/sample/loom/issues/83
Fix it.
Resend must retain invite expiry.
Switch to https://github.com/sample/loom/issues/85
Back off invitation retries exponentially.
Да.
Audit revoked administrator grants with the initiator.
Continue.
Fix duplicate member CSV headers in my personal account local-orchid.
Drop repeated header lines from the member CSV.
Not sure.`,
		`Review the member CSV for duplicate headers.
Run tests.
Log revoked administrator grants to the audit stream.
Yes.
Покрой поиск имён с диакритикой.
Index accented names for directory search.
Now hide deactivated members from search.
Try again.
Retain the original invite expiry on resend.
Implement https://github.com/sample/loom/issues/85
Make invitation retries respect the limit.
Test the first failure.
Summarize it.
Index members for my personal project local-orchid.
Thoughts?`}},
	{"signal", [6]string{"Batch delayed notification delivery", "Recover offline message ordering", "Redact webhook payload in logs", "Validate webhook signature timestamp", "Mute duplicate alert sounds", "Cache unread notification counts"}, [3]string{
		`Review https://github.com/sample/signal/issues/84
Check the webhook signature timestamp before decoding.
Try a replayed signature.
Remove webhook payload from logs.
Keep the timestamp in those logs.
Add a cache for unread notification counts.
Continue.
Restore offline message ordering across reconnects.
Проверь сортировку ещё раз.
Mute duplicate alert sounds when two tabs are open.
Test the tab closing.
Batch delayed notification delivery after sleep.
Rate limit the flush.
Build alerts for my personal project local-orchid.
Can we discuss?`,
		`Fix https://github.com/sample/signal/issues/81
Continue.
Batch delayed notifications by destination.
Recover offline message ordering with a local sequence.
Yes.
Review https://github.com/sample/signal/issues/83
Redact webhook payload in logs on errors too.
Run tests.
Switch to validating the webhook signature timestamp.
Reject stale callbacks.
Mute duplicate alert sounds.
Try again.
Update unread notification counts in cache on logout.
Fix the cache in my personal repository local-orchid.
When?`,
		`Mute duplicate alert sounds in the desktop client.
Исправь.
Implement https://github.com/sample/signal/issues/86
Cache unread notification counts per inbox.
Try again.
Check webhook signature timestamp drift.
Add tests for both directions.
Now redact the webhook payload in logs.
Cover retries too.
Restore offline message ordering when the network returns.
Run tests.
Batch delayed notification delivery by contact.
Продолжай.
Add webhook logs to my personal project local-orchid.
What else?`}},
	{"orchard", [6]string{"Normalize imported parcel coordinates", "Keep map labels readable when zooming", "Filter harvest reports by growing season", "Cache parcel boundary tiles offline", "Restore draft notes after sync", "Avoid duplicate harvest report pages"}, [3]string{
		`Review https://github.com/sample/orchard/issues/85
Get draft notes back after a failed sync.
Check the first empty draft.
Cache parcel boundary tiles for offline work.
Да.
Keep map labels readable when zooming quickly.
Resize them on pinch.
Normalize imported parcel coordinates before saving.
Continue.
Now filter harvest reports by growing season.
Let one season span New Year.
Fix duplicate harvest report pages.
Test the last page.
Build harvest reports in my personal project local-orchid.
Ready?`,
		`Implement https://github.com/sample/orchard/issues/81
Try again.
Support longitude wrapping on parcel import.
Change the map labels for deeper zoom levels.
Run tests.
Filter harvest reports by growing season.
Continue.
Remove duplicate harvest report pages from PDFs.
Проверь последнюю страницу.
Keep offline parcel boundary tiles in cache.
Recover draft notes saved before sync.
Yes.
Try a disconnected phone.
Cache tiles in my personal repo local-orchid.
Could you explain?`,
		`Adjust map labels to stay readable when zooming.
Продолжай.
Fix https://github.com/sample/orchard/issues/84
Store parcel boundaries offline at lower zoom.
Run tests.
Normalize imported parcel coordinates from older CSVs.
What if the axes are swapped?
Recover draft notes when sync restarts.
Continue.
Remove duplicate pages in harvest reports.
Make the exporter stream them.
Filter harvest reports by growing season on the server.
Try again.
Fix reports in my personal project local-orchid.
Any preference?`}},
}

type studyKey struct {
	agent string
	at    int64
}

func studyAt(repo, agent, i int) int64 {
	return gtime().Add(-5*24*time.Hour + time.Duration(i/4)*24*time.Hour + time.Duration(i%4)*5*time.Minute + time.Duration(10*repo+agent)*time.Second).Unix()
}
func studyURL(repo, n int) string {
	return fmt.Sprintf("https://github.com/sample/%s/issues/%d", studies[repo].repo, 81+n)
}

var producers = []string{"kimi", "kilocode", "crush"}

func studyInputs(t *testing.T, home string, holdout bool) (ct.TransportSnapshot, []ai.GenericGrant) {
	cat := gCatalog()
	cat.Snapshot.Records = nil
	var grants []ai.GenericGrant
	for j, data := range studies {
		for k, title := range data.titles {
			u := studyURL(j, k)
			at := time.Unix(studyAt(j, 0, k*2), 0).UTC()
			cat.Snapshot.Records = append(cat.Snapshot.Records, ct.Record{ID: fmt.Sprintf("%026d", len(cat.Snapshot.Records)+1), TaskKind: "github_issue", TaskID: "url:" + u, URL: u, Title: title, ActorID: "github:81", ActorKind: "human", StartUTC: at, EndUTC: at.Add(30 * time.Minute)})
		}
		if (j == 3) != holdout {
			continue
		}
		dir := filepath.Join(home, data.repo)
		proj := filepath.Join(dir, "workspace")
		k, u, c := filepath.Join(dir, ".kimi"), filepath.Join(dir, "ui"), filepath.Join(proj, ".crush")
		gfile(t, filepath.Join(proj, ".git", "config"), "[remote \"origin\"]\n url = git@github.com:sample/"+data.repo+".git\n")
		for a, r := range []string{k, u, c} {
			grants = append(grants, ai.GenericGrant{Provider: producers[a], Project: proj, Root: r})
		}
		h := fmt.Sprintf("%x", md5.Sum([]byte(proj)))
		gfile(t, filepath.Join(k, "kimi.json"), fmt.Sprintf(`{"work_dirs":[{"path":%s}]}`, gjson(proj)))
		gfile(t, filepath.Join(u, "globalState.json"), fmt.Sprintf(`{"taskHistory":[{"id":"s","workspace":%s}]}`, gjson(proj)))
		gcheck(t, os.MkdirAll(c, 0700))
		db, e := sql.Open("sqlite", filepath.Join(c, "crush.db"))
		gcheck(t, e)
		defer db.Close()
		_, e = db.Exec(`CREATE TABLE sessions(id text primary key,parent_session_id text,channel text);
 CREATE TABLE messages(id text primary key,session_id text,role text,created_at integer,model text,parts text,is_summary_message integer);
 INSERT INTO sessions VALUES('s',NULL,NULL),('sub','s',NULL),('other',NULL,'external');
 INSERT INTO messages VALUES('1','sub','user',1776162400,NULL,'[{"type":"text","data":{"text":"worker-control"}}]',0),
 ('2','s','user',1776162401,NULL,'[{"type":"text","data":{"text":"hidden-control","hidden":true}}]',0),
 ('3','s','user',1776162402,NULL,'[{"type":"sub_agent_report","data":{"text":"report-control"}}]',0),
 ('4','other','user',1776162403,NULL,'[{"type":"text","data":{"text":"channel-control"}}]',0);`)
		gcheck(t, e)
		var w, hist strings.Builder
		w.WriteString(`{"type":"metadata","protocol_version":"1.10"}` + "\n")
		var ui []any
		for a, script := range data.scripts {
			lines := strings.Split(script, "\n")
			if len(lines) != 15 {
				t.Fatal("script length")
			}
			for i, text := range lines {
				at := studyAt(j, a, i)
				switch a {
				case 0:
					fmt.Fprintf(&hist, `{"content":%s}`+"\n", gjson(text))
					fmt.Fprintf(&w, `{"timestamp":%d,"message":{"type":"TurnBegin","payload":{"user_input":%s}}}
{"timestamp":%d,"message":{"type":"StatusUpdate","payload":{"message_id":"step%d","token_usage":{"input_other":13,"input_cache_read":6,"input_cache_creation":1,"output":7}}}}
{"timestamp":%d,"message":{"type":"TurnEnd"}}
`, at, gjson(text), at+2, i, at+5)
				case 1:
					ui = append(ui, map[string]any{"type": "ask", "ask": "resume_task", "ts": at*1000 - 1}, map[string]any{"type": "say", "say": "user_feedback", "ts": at * 1000, "text": text}, map[string]any{"type": "say", "say": "api_req_started", "ts": at*1000 + 1, "text": `{"tokensIn":20,"cacheReads":3,"cacheWrites":1,"tokensOut":6}`})
				case 2:
					_, e = db.Exec("INSERT INTO messages VALUES(?,'s','user',?,NULL,?,0)", fmt.Sprint(i+10), at, `[{"type":"text","data":{"text":`+gjson(text)+`}}]`)
					gcheck(t, e)
				}
			}
		}
		w.WriteString(`{"timestamp":1777900000,"message":{"type":"TurnBegin","payload":{"user_input":"flow-control"}}}
{"timestamp":1777900001,"message":{"type":"TurnEnd"}}
`)
		ui = append(ui, map[string]any{"type": "ask", "ask": "followup", "ts": 1777900000000}, map[string]any{"type": "say", "say": "user_feedback", "ts": 1777900001000, "text": "choice-control"})
		gfile(t, filepath.Join(k, "sessions", h, "s", "wire.jsonl"), w.String())
		gfile(t, filepath.Join(k, "user-history", h+".jsonl"), hist.String())
		gfile(t, filepath.Join(u, "tasks", "s", "ui_messages.json"), gjson(ui))
	}
	return cat, grants
}
