package clockoli

import (
	"bytes"
	"crypto/md5"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitycollect"
	store "github.com/Clockoli/cli/internal/activitystore"
	ct "github.com/Clockoli/cli/internal/clockolitime"
	"github.com/Clockoli/cli/pkg/ai"
)

// Labels only enter the scorer, never serialization, collection or retrieval.
// First ten messages per producer are in delta, second ten in ridge.
// -1 is personal and -2 is intentionally ambiguous.
var genericTruth = [3][20]int{
	{0, 0, 0, 1, 1, 2, 2, 3, -1, -2, 6, 6, 7, 7, 8, 8, 9, 9, -1, -2},
	{0, 0, 1, 1, 2, 2, 4, 5, -1, -2, 6, 6, 7, 8, 9, 9, 10, 11, -1, -2},
	{0, 0, 1, 1, 3, 3, 4, 5, -1, -2, 6, 6, 7, 7, 8, 9, 10, 11, -1, -2},
}
var genericPrompts = [3][20]string{
	{
		"Implement https://github.com/example/delta/issues/301",
		"Keep the existing connection pool when refreshing credentials.",
		"Can you run the rotation tests again?",
		"Make the invoice CSV exporter retain decimal precision.",
		"Run the export tests and check trailing zeros.",
		"Fix https://github.com/example/delta/issues/303",
		"Reproduce the missing webhook after restarting the worker.",
		"Make the offline thumbnail generator honor EXIF rotation.",
		"Fix invoice CSV precision in my personal project violet-private.",
		"What do you think?",
		"Review https://github.com/example/ridge/issues/401",
		"Check token rotation with two workers refreshing at once.",
		"Capture the duplicate invoice CSV header when merging shards.",
		"Continue with that fix.",
		"Investigate webhook delivery order after reconnecting.",
		"Run the delivery tests again.",
		"Prevent missing tiles in the offline glacier map.",
		"Run the delivery tests again.",
		"Index the glacier map for my hobby app violet-private.",
		"Which one?",
	},
	{
		"Review https://github.com/example/delta/issues/301",
		"Verify credential rotation on a pooled connection.",
		"Keep decimal precision in invoice CSV export.",
		"Round-trip a zero balance through that exporter.",
		"Make webhook retry idempotent after a crash.",
		"Continue with that fix.",
		"Speed up the account audit index builder.",
		"Expose worker queue depth in the health response.",
		"Add queue depth in my personal project violet-private.",
		"Maybe later?",
		"Implement https://github.com/example/ridge/issues/401",
		"Now cover the failed refresh case.",
		"Remove duplicate invoice CSV headers in sharded exports.",
		"Make reconnect preserve webhook delivery order.",
		"Fix missing glacier map tiles during offline use.",
		"Test an empty tile cache next.",
		"Fix https://github.com/example/ridge/issues/405",
		"Stop logging authentication headers during sync.",
		"Scrub headers in my personal repository violet-private.",
		"What about the other thing?",
	},
	{
		"Review the rotating credentials for the connection pool.",
		"Can you finish that change?",
		"Eliminate invoice CSV export precision loss.",
		"Try a fractional amount.",
		"Fix thumbnail EXIF rotation for offline previews.",
		"Test portrait images too.",
		"Optimize account audit index construction.",
		"Report worker queue depth during health checks.",
		"Build the audit index in my private project violet-private.",
		"Is that enough?",
		"Fix token rotation in the background refresh worker.",
		"Try two workers.",
		"Avoid duplicate headers in invoice CSV shards.",
		"Add a failing regression test.",
		"Ensure webhook delivery order survives a reconnect.",
		"Fix missing offline glacier map tiles.",
		"Review the stale workspace lock cleanup.",
		"Redact authentication headers from sync logs.",
		"Optimize my personal project violet-private webhook.",
		"What was that?",
	},
}

func gcheck(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func gjson(v any) string {
	b, e := json.Marshal(v)
	if e != nil {
		panic(e)
	}
	return string(b)
}
func gfile(t *testing.T, p, data string) {
	t.Helper()
	gcheck(t, os.MkdirAll(filepath.Dir(p), 0700))
	gcheck(t, os.WriteFile(p, []byte(data), 0600))
}
func gtime() time.Time { return time.Date(2026, 5, 5, 18, 0, 0, 0, time.UTC) }
func gstamp(agent, n int) int64 {
	return gtime().Unix() - 8*3600 + int64(n*60+agent+1) + int64(n/10)*5*3600
}
func gCatalog() ct.TransportSnapshot {
	x := ct.TransportSnapshot{Actors: []ct.TransportActor{{Name: "fixture", Kind: "human", ID: "github:81"}}, Repository: ct.RepositoryScope{ID: 77, Branch: "test", StorageLogin: "fixture"}}
	x.Snapshot.Completeness = ct.Complete
	for i, title := range []string{
		"Rotate credentials in connection pool", "Keep decimal precision in invoice CSV export", "Recover webhook retry after worker crash", "Honor EXIF rotation in offline thumbnails", "Optimize account audit index", "Expose worker queue depth in health response",
		"Rotate refresh tokens in background workers", "Duplicate invoice CSV headers in sharded export", "Preserve webhook delivery order on reconnect", "Missing offline glacier map tiles", "Clean up stale workspace lock", "Redact authentication headers in sync logs"} {
		url := fmt.Sprintf("https://github.com/example/%s/issues/%d", []string{"delta", "ridge"}[i/6], 301+(i/6)*100+i%6)
		start := gtime().Add(time.Duration(i-18) * time.Hour)
		x.Snapshot.Records = append(x.Snapshot.Records, ct.Record{ID: fmt.Sprintf("%026d", i+1), TaskKind: "github_issue", TaskID: "url:" + url, URL: url, Title: title, ActorID: "github:81", ActorKind: "human", StartUTC: start, EndUTC: start.Add(time.Hour)})
	}
	return x
}
func gInputs(t *testing.T, home string) []ai.GenericGrant {
	var grants []ai.GenericGrant
	for i, name := range []string{"delta", "ridge"} {
		dir := filepath.Join(home, name)
		proj := filepath.Join(dir, "project")
		gfile(t, filepath.Join(proj, ".git", "config"), "[remote \"origin\"]\n url = git@github.com:example/"+name+".git\n")
		k, u, c := filepath.Join(dir, ".kimi"), filepath.Join(dir, "kilo"), filepath.Join(proj, ".crush")
		grants = append(grants, ai.GenericGrant{Provider: "kimi", Project: proj, Root: k}, ai.GenericGrant{Provider: "kilocode", Project: proj, Root: u}, ai.GenericGrant{Provider: "crush", Project: proj, Root: c})
		h := fmt.Sprintf("%x", md5.Sum([]byte(proj)))
		gfile(t, filepath.Join(k, "kimi.json"), fmt.Sprintf(`{"work_dirs":[{"path":%s}]}`, gjson(proj)))
		gfile(t, filepath.Join(u, "globalState.json"), fmt.Sprintf(`{"taskHistory":[{"id":"q","workspace":%s}]}`, gjson(proj)))
		gcheck(t, os.MkdirAll(c, 0700))
		db, e := sql.Open("sqlite", filepath.Join(c, "crush.db"))
		gcheck(t, e)
		t.Cleanup(func() { db.Close() })
		_, e = db.Exec(`PRAGMA journal_mode=WAL;PRAGMA wal_autocheckpoint=0;
 CREATE TABLE sessions(id text primary key,parent_session_id text,channel text);
 CREATE TABLE messages(id text primary key,session_id text,role text,created_at integer,model text,parts text,is_summary_message integer);
 INSERT INTO sessions VALUES('s',NULL,NULL),('c','s',NULL);
 INSERT INTO messages VALUES('w','c','user',1776162400,NULL,'[{"type":"text","data":{"text":"worker-control"}}]',0),
 ('a','s','user',1776162400,NULL,'[{"type":"text","data":{"text":"hidden-control","hidden":true}}]',0),
 ('t','s','user',1776162400,NULL,'[{"type":"tool_result","data":{"text":"tool-control"}}]',0);`)
		gcheck(t, e)
		var wire, hist strings.Builder
		wire.WriteString(`{"type":"metadata","protocol_version":"1.10"}` + "\n")
		var ui []any
		history := map[string]bool{}
		for j := 10 * i; j < 10*i+10; j++ {
			at := gstamp(0, j)
			prompt := genericPrompts[0][j]
			if !history[prompt] {
				fmt.Fprintf(&hist, "{\"content\":%s}\n", gjson(prompt))
				history[prompt] = true
			}
			fmt.Fprintf(&wire, "{\"timestamp\":%d,\"message\":{\"type\":\"TurnBegin\",\"payload\":{\"user_input\":%s}}}\n", at, gjson(prompt))
			if j != 4 {
				fmt.Fprintf(&wire, `{"timestamp":%d,"message":{"type":"StatusUpdate","payload":{"message_id":"%d","token_usage":{"input_other":15,"input_cache_read":4,"input_cache_creation":1,"output":5}}}}`+"\n", at+3, j)
			}
			fmt.Fprintf(&wire, "{\"timestamp\":%d,\"message\":{\"type\":\"TurnEnd\"}}\n", at+5)
			ts := gstamp(1, j) * 1000
			ui = append(ui, map[string]any{"type": "ask", "ask": "resume_task", "ts": ts - 10}, map[string]any{"type": "say", "say": "user_feedback", "ts": ts, "text": genericPrompts[1][j]}, map[string]any{"type": "say", "say": "api_req_started", "ts": ts + 10, "text": `{"request":"api-control","tokensIn":20,"cacheReads":3,"cacheWrites":1,"tokensOut":6}`})
			_, e = db.Exec("INSERT INTO messages VALUES(?,'s','user',?,NULL,?,0)", fmt.Sprint(j), gstamp(2, j), `[{"type":"text","data":{"text":`+gjson(genericPrompts[2][j])+`}}]`)
			gcheck(t, e)
		}
		wire.WriteString(`{"timestamp":1776162400,"message":{"type":"TurnBegin","payload":{"user_input":"automation-control"}}}
{"timestamp":1776162401,"message":{"type":"TurnEnd"}}
`)
		ui = append(ui, map[string]any{"type": "ask", "ask": "followup", "ts": 1776162400000}, map[string]any{"type": "say", "say": "user_feedback", "ts": 1776162401000, "text": "automatic-choice-control"})
		gfile(t, filepath.Join(k, "sessions", h, "s", "wire.jsonl"), wire.String())
		gfile(t, filepath.Join(k, "user-history", h+".jsonl"), hist.String())
		gfile(t, filepath.Join(u, "tasks", "q", "ui_messages.json"), gjson(ui))
	}
	return grants
}

func TestGenericPipeline(t *testing.T) {
	home, e := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, e)
	grants := gInputs(t, home)
	ctx := t.Context()
	catalog := gCatalog()
	var extractedNative, identified, verified, wrong int
	for i, grant := range grants {
		list, e := ai.DiscoverGeneric(grant)
		gcheck(t, e)
		for _, src := range list {
			r, e := src.Read(ctx, ai.ClockoliJSONLCursor{})
			gcheck(t, e)
			for _, ev := range r.Events {
				if ev.Text == "" {
					continue
				}
				correct := false
				for j, text := range genericPrompts[i%3] {
					if ev.At.Unix() == gstamp(i%3, j) && ev.Text == text {
						extractedNative++
						correct = true
						if ev.Session == []string{"s", "q", "s"}[i%3] {
							identified++
						}
					}
				}
				if ev.Capabilities().Human {
					if correct {
						verified++
					} else {
						wrong++
					}
				}
			}
		}
	}
	t.Logf("native=%d session=%d direct=%d false direct=%d", extractedNative, identified, verified, wrong)
	if extractedNative != 60 || identified != 60 || verified != 40 || wrong != 0 {
		t.Fatal("native evidence")
	}
	for pass := 0; pass < 2; pass++ {
		s, e := store.Open(ctx, store.Options{ConfigDir: filepath.Join(home, "ledger")})
		gcheck(t, e)
		stats, items, e := activitycollect.CollectGeneric(ctx, s, grants, true)
		gcheck(t, e)
		t.Logf("pass %d stats %+v requests=%d", pass, stats, len(items))
		root := t.TempDir()
		g := genericReview{}
		gcheck(t, g.run(ctx, s, catalog, items, gtime(), root))
		for _, text := range []string{"violet-private", "automation-control", "hidden-control", "worker-control", "automatic-choice-control", "api-control", "tool-control"} {
			if bytes.Contains(g.draft, []byte(text)) {
				t.Fatal("private draft")
			}
		}
		type hit struct {
			Alias string  `json:"activity_alias"`
			Score float64 `json:"score"`
		}
		var ranked struct {
			Tasks map[string]struct {
				Ranked []hit `json:"ranked_all"`
			}
		}
		var trace struct {
			Offers map[string]map[string]any `json:"offers"`
		}
		data, e := os.ReadFile(filepath.Join(root, "offline", "retrieval-frozen-v2.json"))
		gcheck(t, e)
		gcheck(t, json.Unmarshal(data, &ranked))
		gcheck(t, json.Unmarshal(g.trace, &trace))
		byEvidence := map[string]string{}
		for a, d := range g.evidence {
			byEvidence[d.ID] = a
		}
		tasks := map[string]string{}
		params, e := automaticSyncScopeForWindow(catalog, activityWindow{gtime().Add(-24 * time.Hour), gtime()})
		gcheck(t, e)
		p := params.prepare
		scope := s.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
		for _, rec := range catalog.Snapshot.Records {
			tasks[rec.URL] = s.ScopedID("clockoli-time-task", scope, rec.TaskKind, rec.TaskID)
		}
		var tp, fp, priv, offered, at1, at3, at5, at4, extracted int
		var tokens, ms int64
		ids := map[string]bool{}
		for _, item := range items {
			a := byEvidence[item.ID]
			agent := map[string]int{"kimi": 0, "kilocode": 1, "crush": 2}[item.Agent]
			j := -1
			for n, text := range genericPrompts[agent] {
				if text == item.Body && item.Start.Unix() == gstamp(agent, n) {
					j = n
				}
			}
			if j < 0 || ids[item.ID] {
				t.Fatal("unexpected extraction")
			}
			ids[item.ID] = true
			extracted++
			if agent == 0 && (j == 15 || j == 17) && a != "" {
				t.Fatal("shared history witness reused")
			}
			want := genericTruth[agent][j]
			target := g.links[item.ID]
			if want < 0 {
				if want == -1 && a != "" {
					priv++
				}
				if target != "" {
					fp++
				}
				continue
			}
			rec := catalog.Snapshot.Records[want]
			expected := runPreparationTaskAlias(rec.URL)
			if target == tasks[rec.URL] {
				tp++
				if agent == 0 {
					ms += 5000
					if j != 4 {
						tokens += 25
					}
				} else if agent == 1 {
					tokens += 26
				}
			} else if target != "" {
				fp++
			}
			if trace.Offers[a][expected] != nil {
				offered++
			}
			var list []string
			scores := map[string]float64{}
			for id, tasks := range ranked.Tasks {
				for _, h := range tasks.Ranked {
					if h.Alias == a {
						list = append(list, id)
						scores[id] = h.Score
						break
					}
				}
			}
			sort.Slice(list, func(i, j int) bool {
				if scores[list[i]] == scores[list[j]] {
					return list[i] < list[j]
				}
				return scores[list[i]] > scores[list[j]]
			})
			for index, id := range list {
				if id == expected {
					if index == 0 {
						at1++
					}
					if index < 3 {
						at3++
					}
					if index < 4 {
						at4++
					}
					if index < 5 {
						at5++
					}
				}
			}
		}
		var cm, ctok int64
		for _, w := range g.calendar.Work {
			if w.Duration != nil {
				cm += *w.Duration
			}
			if w.Tokens != nil {
				ctok += *w.Tokens
			}
		}
		t.Logf("extracted=%d eligible=%d rank=%d/%d/%d/%d offered=%d tp=%d fp=%d pending=%d private=%d reused=%d calendar=%d ms=%d/%d tokens=%d/%d", extracted, g.Eligible, at1, at3, at4, at5, offered, tp, fp, g.Pending, priv, g.Reused, g.CalendarRequests, cm, ms, ctok, tokens)
		if extracted != 40 || tp != 6 || offered != 25 || g.Eligible != 34 || g.Pending != 20 || fp != 0 || priv != 0 || g.CalendarRequests != tp || ms != cm || tokens != ctok || g.ExecutionMS == nil || *g.ExecutionMS != ms || g.Tokens == nil || *g.Tokens != tokens || pass > 0 && g.Reused != tp {
			t.Fatal("unexpected projection")
		}
		gcheck(t, s.Close())
	}
}

func TestGenericBesideFrozenLedger(t *testing.T) {
	s, id := frozenLedger(t)
	want := frozenDigest(t, s, id)
	home, e := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, e)
	grants := gInputs(t, home)
	for pass := 0; pass < 2; pass++ {
		_, items, e := activitycollect.CollectGeneric(t.Context(), s, grants, true)
		gcheck(t, e)
		var g genericReview
		gcheck(t, g.run(t.Context(), s, gCatalog(), items, gtime(), t.TempDir()))
		if g.Linked != 6 || g.CalendarRequests != 6 || pass == 1 && g.Reused != 6 || frozenDigest(t, s, id) != want {
			t.Fatal("mixed ledger drift")
		}
	}
}

func TestGenericForkAndMutableResources(t *testing.T) {
	home, e := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, e)
	ctx := t.Context()
	grants := gInputs(t, home)[:2]
	s, e := store.Open(ctx, store.Options{ConfigDir: filepath.Join(home, "ledger")})
	gcheck(t, e)
	defer s.Close()
	check := func(links int, tokens int64) {
		t.Helper()
		_, items, e := activitycollect.CollectGeneric(ctx, s, grants, true)
		gcheck(t, e)
		var g genericReview
		gcheck(t, g.run(ctx, s, gCatalog(), items, gtime(), t.TempDir()))
		if g.Linked != links || g.CalendarRequests != links || g.Tokens == nil || *g.Tokens != tokens {
			t.Fatalf("links=%d requests=%d tokens=%v", g.Linked, g.CalendarRequests, g.Tokens)
		}
	}
	check(3, 76)
	src, e := ai.DiscoverGeneric(grants[0])
	gcheck(t, e)
	_, _, path := src[0].Location()
	b, e := os.ReadFile(path)
	gcheck(t, e)
	fork := filepath.Join(filepath.Dir(filepath.Dir(path)), "fork", "wire.jsonl")
	gfile(t, fork, string(b))
	check(1, 26)
	gcheck(t, os.Remove(fork))
	check(3, 76)
	src, e = ai.DiscoverGeneric(grants[1])
	gcheck(t, e)
	_, _, path = src[0].Location()
	b, e = os.ReadFile(path)
	gcheck(t, e)
	updated := strings.Replace(string(b), `tokensOut\":6`, `tokensOut\":9`, 1)
	if updated == string(b) {
		t.Fatal("fixture")
	}
	gfile(t, path, updated)
	check(3, 79)
	check(3, 79)
}

func TestGenericConcurrentProviders(t *testing.T) {
	home, e := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, e)
	grants := gInputs(t, home)
	start := make(chan struct{})
	type result struct {
		stats activitycollect.GenericStats
		err   error
	}
	results := make(chan result, 3)
	before := time.Now()
	for idx, grant := range grants[:3] {
		go func() {
			<-start
			// Each grant set is authoritative for its isolated workspace.
			s, e := store.Open(t.Context(), store.Options{ConfigDir: filepath.Join(home, fmt.Sprint(idx))})
			if e != nil {
				results <- result{err: e}
				return
			}
			st, _, e := activitycollect.CollectGeneric(t.Context(), s, []ai.GenericGrant{grant}, true)
			if closeErr := s.Close(); e == nil {
				e = closeErr
			}
			results <- result{st, e}
		}()
	}
	close(start)
	var indexed, records int
	for i := 0; i < 3; i++ {
		r := <-results
		gcheck(t, r.err)
		indexed += r.stats.Indexed
		records += r.stats.Decoded
	}
	t.Logf("three workspaces: %d indexed, %d rows, %s", indexed, records, time.Since(before))
	if indexed != 20 {
		t.Fatal("cross-provider contamination")
	}
}

func TestGenericGrantIsolation(t *testing.T) {
	home, e := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, e)
	grants := gInputs(t, home)
	for i, grant := range grants[:3] {
		sources, e := ai.DiscoverGeneric(grant)
		gcheck(t, e)
		_, _, path := sources[0].Location()
		alias := filepath.Join(home, fmt.Sprint(i)+".jsonl")
		if os.Link(path, alias) == nil {
			if _, e := ai.DiscoverGeneric(grant); e == nil {
				t.Fatal("cross-source alias")
			}
			gcheck(t, os.Remove(alias))
		}
		grant.Project = grants[i+3].Project
		if sources, e := ai.DiscoverGeneric(grant); e == nil && len(sources) > 0 {
			t.Fatal("unverified project")
		}
	}
}

func TestGenericProbableOnly(t *testing.T) {
	home, e := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, e)
	grants := gInputs(t, home)
	s, e := store.Open(t.Context(), store.Options{ConfigDir: filepath.Join(home, "ledger")})
	gcheck(t, e)
	defer s.Close()
	st, items, e := activitycollect.CollectGeneric(t.Context(), s, grants[2:3], true)
	gcheck(t, e)
	if st.Origins["probable"] != 10 || len(items) != 0 {
		t.Fatal("probable admission")
	}
	var g genericReview
	gcheck(t, g.run(t.Context(), s, gCatalog(), items, gtime(), t.TempDir()))
	if g.Pending != 0 || g.Linked != 0 || g.CalendarRequests != 0 || g.Tokens != nil || g.ExecutionMS != nil {
		t.Fatal("no direct evidence")
	}
}
