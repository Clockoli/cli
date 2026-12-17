//go:build clockoli_real_eval

package attributionparity

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run on frozen private preparations. No ground-truth or provider interface.
type studyTask struct {
	URL    string `json:"canonical_url"`
	Title  string
	Offers map[string][]string
	Ranked []struct {
		Alias string `json:"activity_alias"`
		Rank  int
		Score float64
		Repo  bool `json:"repository_hint"`
		Ref   bool `json:"explicit_reference"`
		Terms int  `json:"term_overlap"`
	} `json:"ranked_all"`
}

type diagnostic struct {
	Active                                       *activeEvidence `json:",omitempty"`
	OnlineExact, OnlineEligible, Previous, Scope []string
	Run, Alias, Segment                          string
	Safe                                         bool
	Text                                         []string
	Exact, Initial, Eligible, Strong             []string
	Ranks                                        map[string][]string
	Sizes                                        map[string]int
	Expansions                                   map[string][]extension
}

func TestSegmentStudy(t *testing.T) {
	dir := os.Getenv("FROZEN_STUDY")
	if dir == "" {
		t.Skip("private study only")
	}
	check := func(e error) {
		if e != nil {
			t.Fatal(e)
		}
	}
	real, e := filepath.EvalSymlinks(dir)
	check(e)
	st, e := os.Stat(real)
	check(e)
	if real != dir || !filepath.IsAbs(dir) || st.Mode().Perm()&0077 != 0 {
		t.Fatal("private canonical directory required")
	}
	active := os.Getenv("CLOCKOLI_EXPERIMENTAL_ACTIVE_V5") == "offline"
	name := "study.jsonl"
	if active {
		name = "active.jsonl"
	}
	out, e := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	check(e)
	defer out.Close()
	w := bufio.NewWriter(out)
	enc := json.NewEncoder(w)
	dirs, e := filepath.Glob(filepath.Join(dir, "run????", "port", "batch", "preflight-trace-v4.json"))
	check(e)
	if len(dirs) == 0 {
		t.Fatal("no preparations")
	}
	for _, file := range dirs {
		batch := filepath.Dir(file)
		port := filepath.Dir(batch)
		root := filepath.Dir(port)
		var raw struct{ Tasks map[string]studyTask }
		var m struct{ Tasks map[string]taskInfo }
		var tr struct{ Offers map[string]map[string]any }
		check(readJSON(file, &tr))
		check(readJSON(filepath.Join(batch, "retrieval-frozen-v2.json"), &raw))
		check(readJSON(filepath.Join(root, "manifest.json"), &m))
		db, e := openDB(filepath.Join(port, "activity.sqlite"))
		check(e)
		lo, hi := os.Getenv("FROZEN_FROM"), os.Getenv("FROZEN_TO")
		records, e := readActivities(db, true, lo, hi)
		check(e)
		var inv map[string]struct {
			Path  string `json:"source_path"`
			SID   string `json:"native_session_id"`
			Agent string
		}
		check(readJSON(root+".json", &inv))
		containers := map[string]string{}
		for key, item := range inv {
			if item.Agent == "codex" {
				if folder := DesktopContainer(item.Path, item.SID); folder != "" {
					containers[key] = folder
				}
			}
		}
		names, e := desktopTurns(db, containers)
		check(e)
		projects := map[string]string{}
		for _, t := range raw.Tasks {
			registerProject(projects, t.URL)
		}
		check(db.Close())
		index := map[string]*turnEvidence{}
		var turns []*turnEvidence
		for k, r := range records {
			a := newTurn(r, tr.Offers[k])
			resolveContainer(a, names[k], projects)
			index[k] = a
			turns = append(turns, a)
		}
		type flags struct {
			active, neighbor bool
			starts           []time.Time
		}
		catalog := map[string]flags{}
		for id, v := range raw.Tasks {
			info := map[string]any{"canonical_url": v.URL, "title": v.Title}
			var f flags
			for _, iv := range m.Tasks[id].Intervals {
				start, end := parseTime(iv.Start), parseTime(iv.End)
				if iv.Start < hi && iv.End > lo {
					f.active = true
				}
				if start.Before(parseTime(hi).Add(7*24*time.Hour)) && end.After(parseTime(lo).Add(-7*24*time.Hour)) {
					f.neighbor = true
				}
				f.starts = append(f.starts, start)
			}
			catalog[id] = f
			kept := stringSet(v.Offers["200"])
			for _, h := range v.Ranked {
				a := index[h.Alias]
				if a == nil || !kept[h.Alias] {
					continue
				}
				near := false
				if h.Repo || a.Project != "" {
					for _, stamp := range f.starts {
						if stamp.Before(a.Time) && a.Time.Sub(stamp) < 7*24*time.Hour {
							near = true
							break
						}
					}
				}
				a.consider(id, info, cue{Near: near, Score: h.Score, Rank: h.Rank, Related: h.Repo, Explicit: h.Ref})
			}
		}
		orderTurns(turns)
		if active {
			// Replace mutable titles and start-only estimates for the chronological
			// control with first-observed, version-bounded descriptions.
			var revisions map[string]struct {
				Title  string
				Starts []string
			}
			check(readJSON(filepath.Join(dir, "availability.json"), &revisions))
			if len(revisions) != len(raw.Tasks) {
				t.Fatal("unbound catalog")
			}
			for k, v := range raw.Tasks {
				rev, ok := revisions[k]
				if !ok {
					t.Fatal("unknown project")
				}
				v.Title = rev.Title
				raw.Tasks[k] = v
				t := m.Tasks[k]
				t.Intervals = nil
				for _, st := range rev.Starts {
					t.Intervals = append(t.Intervals, interval{Start: st})
				}
				m.Tasks[k] = t
			}
		}
		online := causalTurns(turns, raw.Tasks, m.Tasks)
		var prev *turnEvidence
		group := ""
		for i, a := range turns {
			if cutSegment(prev, a, false) || subjectBreak(turns, i) {
				group = a.Row.Alias
			}
			prev = a
			d := diagnostic{Run: filepath.Base(root), Alias: a.Row.Alias, Segment: group, Safe: a.Safe, Exact: a.Exact, Initial: a.Initial, Ranks: map[string][]string{}, Sizes: map[string]int{}, Expansions: map[string][]extension{}}
			if a.Safe || len(a.Initial) > 0 {
				d.Text, _ = instructionEvidence(stringsJSON(a.Row.Chunks), instructionBudget)
			}
			add := func(id, kind string) {
				d.Sizes[kind]++
				if len(d.Ranks[kind]) < 10 {
					d.Ranks[kind] = append(d.Ranks[kind], id)
				}
			}
			for _, c := range a.Choices {
				id := c.ID
				f := catalog[id]
				add(id, "full")
				if f.active {
					add(id, "active")
				}
				if f.neighbor {
					add(id, "neighbor")
				}
				if c.Related && !c.Container {
					add(id, "repo")
				}
				if c.Explicit {
					add(id, "explicit")
				}
				if c.Explicit || f.active {
					add(id, "plus")
				}
				for _, st := range f.starts {
					if st.Before(a.Time) && a.Time.Sub(st) <= 14*24*time.Hour {
						add(id, "recent")
						break
					}
				}
				if c.Lexical && !c.Container {
					d.Eligible = append(d.Eligible, id)
				}
				if c.Strong {
					d.Strong = append(d.Strong, id)
				}
			}
			for name, p := range map[string]segmentPolicy{
				"C1": {Width: 1, Loose: true}, "C3": {Width: 3, Loose: true}, "C8": {Width: 8, Loose: true},
				"D": {Width: 8}, "E": {Width: 8, OnlyVerified: true},
				"F0": {Width: 8, Relax: true},
				"F":  {Width: 12, Relax: true, Hybrid: true}, "back": {Width: 12, Later: true, Relax: true, Hybrid: true},
				"stress": {Width: 12, OnlyVerified: true, Hybrid: true},
			} {
				d.Expansions[name] = p.expand(turns, i)
			}
			if strings.TrimSpace(d.Alias) == "" {
				t.Fatal("empty identity")
			}
			chronological(&d, online, i)
			if active {
				d.Active = projectActive(turns, i, raw.Tasks, projects)
				d.Text = nil
				d.Expansions = map[string][]extension{"chronF": d.Expansions["chronF"]}
			}
			check(enc.Encode(d))
		}
	}
	check(w.Flush())
}
