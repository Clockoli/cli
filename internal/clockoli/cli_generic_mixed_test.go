package clockoli

import (
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/Clockoli/cli/internal/activitycollect"
	ct "github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Only a sealed copy is opened. The calendar contributes URLs and titles,
// never links. Require the task's existing scoped HMAC and revision before
// generating any fixture. No historical task, publication or cache is seeded.
func TestGenericSameFrozenScope(t *testing.T) {
	var db *sql.DB
	s, id := frozenLedger(t, func(d *sql.DB) { db = d })
	ctx := t.Context()
	history := func() string {
		h := sha256.New()
		for _, q := range []string{
			"SELECT * FROM reconciliation_decisions WHERE algorithm_version NOT LIKE 'generic-%' ORDER BY id",
			"SELECT l.* FROM reconciliation_links l JOIN reconciliation_decisions d ON d.id=l.decision_id WHERE d.algorithm_version NOT LIKE 'generic-%' ORDER BY l.decision_id,l.task_id",
			"SELECT * FROM reconciliation_publications WHERE algorithm_version NOT LIKE 'generic-%' ORDER BY rowid",
			"SELECT * FROM time_entries ORDER BY id", "SELECT * FROM time_scopes ORDER BY id", "SELECT * FROM attribution_tasks ORDER BY id",
			"SELECT * FROM codex_responses ORDER BY source_id,operation_id,response_id", "SELECT * FROM instruction_spans ORDER BY source_id,operation_id", "SELECT * FROM native_executions ORDER BY source_id,operation_id",
		} {
			rows, e := db.Query(q)
			gcheck(t, e)
			cols, e := rows.Columns()
			gcheck(t, e)
			for rows.Next() {
				vals := make([]any, len(cols))
				ptr := make([]any, len(cols))
				for j := range ptr {
					ptr[j] = &vals[j]
				}
				gcheck(t, rows.Scan(ptr...))
				gcheck(t, json.NewEncoder(h).Encode(vals))
			}
			gcheck(t, rows.Err())
			gcheck(t, rows.Close())
		}
		return string(h.Sum(nil))
	}
	old := history()
	b, e := os.ReadFile(filepath.Join(os.Getenv("CLOCKOLI_FROZEN_REPLAY"), "calendar.json"))
	if e != nil {
		t.Fatal("missing sealed calendar")
	}
	var cal taskCalendar
	gcheck(t, json.Unmarshal(b, &cal))
	now, e := time.Parse(time.RFC3339, os.Getenv("CLOCKOLI_REPORT_END"))
	gcheck(t, e)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -6)
	before, e := s.TimeReport(ctx, start.UnixMilli(), now.UnixMilli())
	gcheck(t, e)
	var snap ct.TransportSnapshot
	snap.Repository = ct.RepositoryScope{ID: cal.Repo, Branch: cal.Branch, StorageLogin: cal.Login}
	var selected string
	var at int64
	for _, task := range cal.Tasks {
		kind := "github_issue"
		if strings.Contains(task.URL, "/pull/") {
			kind = "github_pr"
		}
		key := s.ScopedID("clockoli-time-task", id, kind, "url:"+task.URL)
		_, ok, e := s.AttributionTaskRevision(ctx, key)
		gcheck(t, e)
		if !ok {
			continue
		}
		for _, span := range task.Human {
			snap.Snapshot.Records = append(snap.Snapshot.Records, ct.Record{TaskKind: kind, TaskID: "url:" + task.URL, URL: task.URL, Title: task.Title, StartUTC: time.UnixMilli(span[0]).UTC(), EndUTC: time.UnixMilli(span[1]).UTC()})
		}
		if selected == "" && len(task.Human) > 0 {
			for _, w := range before.AIWork.Samples {
				if len(w.Tasks) == 1 && w.Tasks[0] == key && w.Duration != nil && *w.Duration > 20000 && w.At > start.UnixMilli() {
					at = w.At/1000 + 2
					selected = task.URL
					break
				}
			}
		}
	}
	if selected == "" {
		t.Fatal("need authorized overlapping task")
	}
	prior, e := projectScope(s, snap, id, start, now)
	gcheck(t, e)
	home, e := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, e)
	u, e := url.Parse(selected)
	gcheck(t, e)
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	proj := filepath.Join(home, "repo")
	k := filepath.Join(home, "kimi")
	gfile(t, filepath.Join(proj, ".git", "config"), "[remote \"origin\"]\n url = git@github.com:"+strings.Join(parts[:2], "/")+".git\n")
	h := fmt.Sprintf("%x", md5.Sum([]byte(proj)))
	gfile(t, filepath.Join(k, "kimi.json"), fmt.Sprintf(`{"work_dirs":[{"path":%s}]}`, gjson(proj)))
	msg := gjson("Review " + selected)
	gfile(t, filepath.Join(k, "user-history", h+".jsonl"), fmt.Sprintf(`{"content":%s}`+"\n", msg))
	gfile(t, filepath.Join(k, "sessions", h, "s", "wire.jsonl"), fmt.Sprintf(`{"type":"metadata","protocol_version":"1.10"}
{"timestamp":%d,"message":{"type":"TurnBegin","payload":{"user_input":%s}}}
{"timestamp":%d,"message":{"type":"StatusUpdate","payload":{"message_id":"1","token_usage":{"input_other":15,"input_cache_read":4,"input_cache_creation":1,"output":5}}}}
{"timestamp":%d,"message":{"type":"TurnEnd"}}
`, at, msg, at+3, at+5))
	for pass := 0; pass < 2; pass++ {
		_, items, e := activitycollect.CollectGeneric(ctx, s, []ai.GenericGrant{{Provider: "kimi", Root: k, Project: proj}}, true)
		gcheck(t, e)
		root := t.TempDir()
		p := AttributionRunPreparation{CohortStartUTC: start.Format("2006-01-02T15:04:05.000Z"), CutoffUTC: now.Format("2006-01-02T15:04:05.000Z"), Graph: filepath.Join(root, "graph")}
		graph, e := ct.VerifiedRelationshipGraph(snap)
		gcheck(t, e)
		gcheck(t, os.WriteFile(p.Graph, graph, 0600))
		var g genericReview
		gcheck(t, g.reviewScope(ctx, s, snap, items, start, now, root, p, id))
		if g.Linked != 1 || g.Reused != pass || g.Pending != 0 || history() != old {
			t.Fatal("decision or history drift", g.Linked, g.Reused, g.Pending)
		}
		after, e := s.TimeReport(ctx, start.UnixMilli(), now.UnixMilli())
		gcheck(t, e)
		a, z := before.AIWork.Total, after.AIWork.Total
		if *z.Duration-*a.Duration != 5000 || *z.Elapsed != *a.Elapsed || *z.Tokens-*a.Tokens != 25 || z.Requests != a.Requests+1 || gjson(before.HumanTimeMS) != gjson(after.HumanTimeMS) {
			t.Fatal("incorrect totals")
		}
		extra := 0
		var kept []calendarWork
		for _, w := range g.calendar.Work {
			if w.Agent == "kimi" {
				extra++
				if len(w.Tasks) != 1 || g.calendar.Tasks[w.Tasks[0]].URL != selected {
					t.Fatal("wrong task")
				}
				continue
			}
			kept = append(kept, w)
		}
		v1, limited := bridgeCalendarV1(g.calendar)
		if !limited || gjson(v1.Work) != gjson(kept) || gjson(v1.Tasks) != gjson(prior.Tasks) {
			t.Fatal("v1 compatibility")
		}
		if extra != 1 || gjson(prior.Tasks) != gjson(g.calendar.Tasks) || len(prior.Work) != len(kept) {
			t.Fatal("calendar drift")
		}
		for i, w := range kept {
			w.Request = prior.Work[i].Request
			if gjson(w) != gjson(prior.Work[i]) {
				t.Fatal("work drift")
			}
		}
		t.Logf("pass=%d preserved=%d extra=%d", pass, len(kept), extra)
	}
}
