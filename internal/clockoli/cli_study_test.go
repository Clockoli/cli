package clockoli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/Clockoli/cli/internal/activitycollect"
	store "github.com/Clockoli/cli/internal/activitystore"
	parity "github.com/Clockoli/cli/internal/attributionparity"
	provider "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/pkg/ai"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

type studyResult struct {
	wire  []byte
	truth map[string]string
}
type studyAnswer struct {
	code string
	task int
	text string
}
type studyHit struct {
	ID    string  `json:"activity_alias"`
	Score float64 `json:"score"`
	Rank  int     `json:"rank"`
	Terms int     `json:"term_overlap"`
	Repo  bool    `json:"repository_hint"`
}

func runStudy(t *testing.T, set string) studyResult {
	home, e := filepath.EvalSymlinks(t.TempDir())
	gcheck(t, e)
	cat := gCatalog()
	var grants []ai.GenericGrant
	switch set {
	case "reference":
		grants = gInputs(t, home)
	case "development", "holdout":
		cat, grants = studyInputs(t, home, set == "holdout")
	default:
		t.Fatal("synthetic only")
	}
	ctx := t.Context()
	s, e := store.Open(ctx, store.Options{ConfigDir: filepath.Join(home, "ledger")})
	gcheck(t, e)
	defer s.Close()
	stats, items, e := activitycollect.CollectGeneric(ctx, s, grants, true)
	gcheck(t, e)
	root := t.TempDir()
	g := genericReview{adjacent: true}
	gcheck(t, g.run(ctx, s, cat, items, gtime(), root))
	var draft any
	gcheck(t, json.Unmarshal(g.draft, &draft))
	payload, e := generalProviderProjection(draft)
	gcheck(t, e)
	wire, e := parity.SerializeBatch([]byte(provider.BatchPreamble), payload)
	gcheck(t, e)
	cases, e := provider.ValidateBatchWire(wire)
	gcheck(t, e)
	semantic := map[string]bool{}
	for _, c := range cases {
		semantic[c.ID] = true
	}
	for _, v := range []string{"local-orchid", "violet-private", "-control"} {
		if bytes.Contains(wire, []byte(v)) {
			t.Fatal("negative control in wire")
		}
	}
	// Join expected outcomes only after the final provider wire has been sealed.
	answers := map[studyKey]studyAnswer{}
	if set == "reference" {
		for a, group := range genericTruth {
			for j, v := range group {
				answers[studyKey{producers[a], gstamp(a, j)}] = studyAnswer{fmt.Sprintf("%s-%02d", producers[a], j+1), v, genericPrompts[a][j]}
			}
		}
	} else {
		for r, groups := range studyLabels {
			if (r == 3) != (set == "holdout") {
				continue
			}
			for a, group := range groups {
				for j, v := range group {
					if v >= 0 {
						v += 6 * r
					}
					answers[studyKey{producers[a], studyAt(r, a, j)}] = studyAnswer{fmt.Sprintf("%d-%s-%02d", r, producers[a], j+1), v, strings.Split(studies[r].scripts[a], "\n")[j]}
				}
			}
		}
	}
	var ranked struct {
		Tasks map[string]struct {
			Ranked []studyHit `json:"ranked_all"`
		}
	}
	var trace struct {
		Offers map[string]map[string]struct{ Evidence string }
	}
	raw, e := os.ReadFile(filepath.Join(root, "offline", "retrieval-frozen-v2.json"))
	gcheck(t, e)
	gcheck(t, json.Unmarshal(raw, &ranked))
	gcheck(t, json.Unmarshal(g.trace, &trace))
	alias := map[string]string{}
	for a, v := range g.evidence {
		alias[v.ID] = a
	}
	indexed := map[studyKey]string{}
	for _, v := range items {
		key := studyKey{v.Agent, v.Start.Unix()}
		if indexed[key] != "" || answers[key].text != v.Body {
			t.Fatal("unexpected indexed request")
		}
		indexed[key] = v.ID
	}
	scopeParams, e := automaticSyncScopeForWindow(cat, activityWindow{gtime().Add(-time.Hour), gtime()})
	gcheck(t, e)
	p := scopeParams.prepare
	scope := s.ScopedID("clockoli-time-scope", p.Destination, p.StorageLogin, p.ActorKind, p.ActorID)
	truth := map[string]string{}
	var metrics [6]int
	var eligible, positive, linked, native, verified, fp, excess, actualOffers, semanticPos int
	found := map[studyKey]bool{}
	for _, grant := range grants {
		list, e := ai.DiscoverGeneric(grant)
		gcheck(t, e)
		for _, src := range list {
			data, e := src.Read(ctx, ai.ClockoliJSONLCursor{})
			gcheck(t, e)
			for _, ev := range data.Events {
				if ev.Text == "" {
					continue
				}
				k := studyKey{grant.Provider, ev.At.Unix()}
				a, expected := answers[k]
				if !expected || a.text != ev.Text || found[k] {
					excess++
					if ev.Capabilities().Human {
						t.Fatal("control promoted")
					}
					continue
				}
				found[k] = true
				native++
				if ev.Capabilities().Human {
					verified++
				}
			}
		}
	}
	var lines []string
	for key, ans := range answers {
		id := indexed[key]
		a := alias[id]
		got := g.links[id]
		if len(trace.Offers[a]) > 0 {
			actualOffers++
		}
		if ans.task < 0 {
			if got != "" || ans.task == -1 && a != "" {
				t.Fatal("negative assignment or privacy failure")
			}
			continue
		}
		positive++
		if !found[key] {
			t.Fatal("missing instruction")
		}
		rec := cat.Snapshot.Records[ans.task]
		target := runPreparationTaskAlias(rec.URL)
		if a != "" {
			truth[a] = target
			eligible++
		}
		if semantic[a] {
			semanticPos++
		}
		if got != "" {
			if got == s.ScopedID("clockoli-time-task", scope, rec.TaskKind, rec.TaskID) {
				linked++
			} else {
				fp++
			}
		}
		var names []string
		hits := map[string]studyHit{}
		for task, info := range ranked.Tasks {
			for _, h := range info.Ranked {
				if h.ID == a {
					hits[task] = h
					names = append(names, task)
					break
				}
			}
		}
		sort.Slice(names, func(i, j int) bool {
			l, r := names[i], names[j]
			if hits[l].Score == hits[r].Score {
				return l < r
			}
			return hits[l].Score > hits[r].Score
		})
		pos := 0
		for i, v := range names {
			if v == target {
				pos = i + 1
				for j, cut := range []int{1, 3, 4, 5} {
					if pos <= cut {
						metrics[j]++
					}
				}
			}
		}
		option, offered := trace.Offers[a][target]
		if offered {
			metrics[4]++
		}
		if pos > 0 && pos <= 5 && !offered {
			metrics[5]++
		}
		h := hits[target]
		why := option.Evidence
		switch {
		case id == "":
			why = "origin"
		case a == "":
			why = "shared-witness"
		case !offered && pos == 0:
			why = "not-ranked"
		case !offered && h.Rank > 200:
			why = "task-cut"
		case !offered && h.Terms == 0:
			why = "no-overlap"
		case !offered:
			why = "filtered"
		}
		lines = append(lines, fmt.Sprintf("%s,%d,%d,%d,%d,%t,%d,%t,%t,%t,%s", ans.code, ans.task, pos, h.Rank, h.Terms, h.Repo, len(trace.Offers[a]), offered, got != "", semantic[a], why))
	}
	sort.Strings(lines)
	for _, v := range lines {
		t.Log("row", set, v)
	}
	t.Logf("study=%s human=%d extracted=%d extra=%d corroborated=%d indexed=%d eligible=%d positives=%d eligiblePos=%d top1/3/4/5+offered+lost=%v offeredAny=%d linked=%d incorrect=%d semantic=%d semanticPos=%d bytes=%d", set, len(answers), native, excess, verified, stats.Indexed, g.Eligible, positive, eligible, metrics, actualOffers, linked, fp, len(cases), semanticPos, len(wire))
	if set == "reference" && (metrics[4] < 29 || linked != 6) {
		t.Fatal("continuation regression")
	}
	if linked != g.CalendarRequests || g.Linked != linked || fp != 0 || verified != stats.Indexed || native != len(answers) || len(cases) != g.Pending {
		t.Fatal("study invariant")
	}
	return studyResult{wire, truth}
}
func TestSyntheticStudy(t *testing.T) {
	for _, set := range []string{"reference", "development", "holdout"} {
		t.Run(set, func(t *testing.T) { runStudy(t, set) })
	}
}
