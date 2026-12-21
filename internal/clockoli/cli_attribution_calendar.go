package clockoli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
)

type calendarTask struct {
	URL   string     `json:"url"`
	Title string     `json:"title"`
	Human [][2]int64 `json:"human"`
}
type calendarWork struct {
	Basis     string `json:"basis,omitempty"`
	Request   int    `json:"request"`
	Agent     string `json:"agent"`
	Tasks     []int  `json:"tasks"`
	At        int64  `json:"at"`
	End       int64  `json:"end"`
	Duration  *int64 `json:"duration"`
	Input     *int64 `json:"input"`
	Cached    *int64 `json:"cached"`
	Write     *int64 `json:"write"`
	Output    *int64 `json:"output"`
	Reasoning *int64 `json:"reasoning"`
	Tokens    *int64 `json:"tokens"`
}
type taskCalendar struct {
	Version   int            `json:"version"`
	Repo      int64          `json:"repo"`
	Branch    string         `json:"branch"`
	Login     string         `json:"login"`
	Generated int64          `json:"generated"`
	From      int64          `json:"from"`
	Tasks     []calendarTask `json:"tasks"`
	Work      []calendarWork `json:"work"`
}

// Project only live links in the authenticated bridge scope. Local ordinals
// group parent/worker measurements without exporting native identifiers.
func calendarProjection(s *activitystore.Store, t clockolitime.TransportSnapshot, now time.Time) (taskCalendar, error) {
	var out taskCalendar
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -6)
	// Calendar publication accepts every verified Clockoli task kind. The MVP
	// sync preflight requires URLs for its own matcher, but a manual/Jira/Trello
	// task can be a valid Strategy D owner without one.
	if t.Snapshot.Completeness != clockolitime.Complete || len(t.Actors) != 1 || t.Repository.ID <= 0 || t.Repository.Branch == "" || t.Repository.StorageLogin == "" {
		return out, errors.New("incomplete time scope")
	}
	actor := t.Actors[0]
	if actor.Kind == "" || actor.ID == "" || actor.Name != t.Repository.StorageLogin {
		return out, errors.New("ambiguous actor")
	}
	for _, record := range t.Snapshot.Records {
		if record.ActorKind != actor.Kind || record.ActorID != actor.ID || record.StartUTC.IsZero() || record.EndUTC.Before(record.StartUTC) {
			return out, errors.New("incomplete actor projection")
		}
	}
	scope := s.ScopedID("clockoli-time-scope", fmt.Sprintf("github:%d:%s", t.Repository.ID, t.Repository.Branch), t.Repository.StorageLogin, actor.Kind, actor.ID)
	return projectScope(s, t, scope, from, now)
}
func projectScope(s *activitystore.Store, t clockolitime.TransportSnapshot, scope string, from, now time.Time) (taskCalendar, error) {
	var out taskCalendar
	samples, e := s.WorkSamples(context.Background(), scope, from.UnixMilli(), now.UnixMilli())
	if e != nil {
		return out, e
	}
	out = taskCalendar{1, t.Repository.ID, t.Repository.Branch, t.Repository.StorageLogin, now.UnixMilli(), from.UnixMilli(), []calendarTask{}, []calendarWork{}}
	ids := map[string]int{}
	measured := map[int]bool{}
	for _, sample := range samples {
		if sample.Operation {
			measured[sample.Request] = true
		}
		for _, task := range sample.Tasks {
			ids[task] = -1
		}
	}
	latest := map[string]int64{}
	for _, record := range t.Snapshot.CatalogRecords() {
		key := s.ScopedID("clockoli-time-task", scope, record.TaskKind, record.TaskID)
		i, ok := ids[key]
		if !ok {
			continue
		}
		if i < 0 {
			i = len(out.Tasks)
			ids[key] = i
			out.Tasks = append(out.Tasks, calendarTask{URL: record.URL, Human: [][2]int64{}})
		}
		task := &out.Tasks[i]
		if task.URL != record.URL {
			return taskCalendar{}, errors.New("ambiguous task URL")
		}
		if record.EndUTC.IsZero() {
			task.Title = record.Title
			continue
		}
		lo, hi := record.StartUTC.UnixMilli(), record.EndUTC.UnixMilli()
		if hi > latest[key] {
			task.Title = record.Title
			latest[key] = hi
		}
		if hi > out.From && lo < out.Generated {
			task.Human = append(task.Human, [2]int64{max(lo, out.From), min(hi, out.Generated)})
		}
	}
	for _, m := range samples {
		if !m.Operation && measured[m.Request] {
			continue
		}
		w := calendarWork{m.Basis, m.Request, m.Agent, nil, m.At, m.End, m.Duration, m.Input, m.Cached, m.CacheWrite, m.Output, m.Reasoning, m.Tokens}
		// Calendar v1 has one wire shape per physical worker or task-only
		// counter. Retain finer provenance in the local ledger and report.
		switch m.Basis {
		case "derived-worker":
			w.Basis = ""
		case "hermes-session-snapshot":
			w.Basis = "hermes-session"
		}
		if m.Basis == "derived-parent" && m.TokenEvents == 1 && m.TokenTotals == 1 {
			w.Basis = "derived-owned-parent"
		}
		if m.TokenTotals != m.TokenEvents {
			w.Tokens = nil
		}
		for _, id := range m.Tasks {
			i := ids[id]
			if i < 0 {
				return taskCalendar{}, errors.New("task missing in bridge")
			}
			w.Tasks = append(w.Tasks, i)
		}
		out.Work = append(out.Work, w)
	}
	return out, nil
}

// The installed v1 reader rejects the entire document on an unknown
// agent or an unreferenced task. Keep the complete ledger projection intact
// and restrict only the final write until the receiver supports more agents.
func bridgeCalendarV1(full taskCalendar) (taskCalendar, bool) {
	supported := func(agent string) bool {
		switch agent {
		case "codex", "claude", "hermes", "opencode":
			return true
		}
		return false
	}
	limited := false
	for _, w := range full.Work {
		if !supported(w.Agent) {
			limited = true
			break
		}
	}
	if !limited {
		return full, false
	}
	out := full
	out.Tasks = []calendarTask{}
	out.Work = []calendarWork{}
	remap := make(map[int]int)
	for _, w := range full.Work {
		if !supported(w.Agent) {
			continue
		}
		for _, i := range w.Tasks {
			remap[i] = 0
		}
	}
	for i, t := range full.Tasks {
		if _, ok := remap[i]; ok {
			remap[i] = len(out.Tasks)
			out.Tasks = append(out.Tasks, t)
		}
	}
	for _, w := range full.Work {
		if !supported(w.Agent) {
			continue
		}
		tasks := make([]int, len(w.Tasks))
		for j, i := range w.Tasks {
			tasks[j] = remap[i]
		}
		w.Tasks = tasks
		out.Work = append(out.Work, w)
	}
	return out, true
}

func publishTaskCalendar(t clockolitime.TransportSnapshot) (int, error) {
	n, _, e := publishCalendarAt(t, time.Now(), false)
	return n, e
}
func publishCalendarAt(t clockolitime.TransportSnapshot, now time.Time, partial bool) (int, bool, error) {
	path, e := attributionConsentPath()
	if e != nil || !attributionRunHasConsent() {
		return 0, false, errors.New("history consent unavailable")
	}
	root := filepath.Dir(path)
	s, e := activitystore.OpenExisting(context.Background(), activitystore.Options{DBPath: filepath.Join(root, "activity.sqlite"), ConfigDir: root})
	if e != nil {
		return 0, false, e
	}
	defer s.Close()
	calendar, e := calendarProjection(s, t, now)
	if e != nil {
		return 0, false, e
	}
	calendar, limited := bridgeCalendarV1(calendar)
	if partial && len(calendar.Work) == 0 {
		return 0, false, errors.New("partial sync has no current work")
	}
	b, e := json.Marshal(calendar)
	if e != nil {
		return 0, false, e
	}
	return len(calendar.Tasks), limited, clockolitime.WriteCalendar(t, b)
}

func runAttributionCalendar(args []string, out, diag io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(diag, "Usage: clockoli attribution calendar")
		return 2
	}
	t, e := latestCalendarSnapshot()
	if e == nil {
		if n, e := publishTaskCalendar(t); e == nil {
			fmt.Fprintf(out, "{\"state\":\"published\",\"tasks\":%d,\"coverage\":\"partial\"}\n", n)
			return 0
		}
	}
	fmt.Fprintln(diag, "Local calendar unavailable. Check the private bridge snapshot and saved consent.")
	return 1
}

func latestCalendarSnapshot() (clockolitime.TransportSnapshot, error) {
	path := os.Getenv("CLOCKOLI_BRIDGE_DIR")
	if path == "" {
		base, e := os.UserConfigDir()
		if e == nil {
			path = filepath.Join(base, "clockoli", "bridge")
		}
	}
	return clockolitime.LatestLocalTransport(path)

}

// Only the default live report may overlay the latest complete, actor-bound
// local snapshot. Explicit databases and historical windows remain reproducible.
func latestTaskHuman(s *activitystore.Store, report *activitystore.TimeReport, t clockolitime.TransportSnapshot, lo, hi int64) {
	flags, err := automaticSyncScopeForWindow(t, activityWindow{time.UnixMilli(lo).UTC(), time.UnixMilli(hi).UTC()})
	if err != nil {
		return
	}
	p := flags.prepare
	scope := s.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
	totals := map[string]int64{}
	for _, r := range t.Snapshot.Records {
		id := s.ScopedID("clockoli-time-task", scope, r.TaskKind, r.TaskID)
		totals[id] += max(int64(0), min(hi, r.EndUTC.UnixMilli())-max(lo, r.StartUTC.UnixMilli()))
	}
	report.ApplyHumanSnapshot(totals)
}
