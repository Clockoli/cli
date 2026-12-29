package clockoligit

import (
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/clockolitime"
)

type WindowTotals struct {
	Tasks          int        `json:"tasks"`
	CanonicalTasks int        `json:"canonical_tasks"`
	Repositories   int        `json:"github_repositories_from_urls"`
	Records        int        `json:"completed_records"`
	HumanMS        int64      `json:"human_ms"`
	Oldest         *time.Time `json:"oldest_record,omitempty"`
	Newest         *time.Time `json:"latest_completion,omitempty"`
}

type RecordDifference struct {
	ID     string   `json:"record_id"`
	Fields []string `json:"fields"`
}

type CandidateComparison struct {
	State             string         `json:"state"`
	Both              int            `json:"in_both"`
	BridgeOnly        int            `json:"bridge_only"`
	GitOnly           int            `json:"git_only"`
	BridgeOnlyReasons map[string]int `json:"bridge_only_reasons,omitempty"`
	GitOnlyReasons    map[string]int `json:"git_only_reasons,omitempty"`
	WindowStart       time.Time      `json:"window_start"`
	AsOf              time.Time      `json:"as_of"`
	ObservedUserRows  *int           `json:"observed_user_rows,omitempty"`
	ObservationCapped bool           `json:"observation_count_capped,omitempty"`
}

const ComparisonVersion = 1

type Comparison struct {
	Version              int                  `json:"version"`
	State                string               `json:"state"`
	BridgeFreshness      string               `json:"bridge_freshness,omitempty"`
	BridgeGeneration     string               `json:"bridge_generation,omitempty"`
	BridgeHead           string               `json:"bridge_revision,omitempty"`
	GitHead              string               `json:"git_revision,omitempty"`
	BridgeObserved       time.Time            `json:"bridge_observed,omitempty"`
	WindowStart          time.Time            `json:"window_start,omitempty"`
	WindowEnd            time.Time            `json:"window_end,omitempty"`
	RevisionRelation     string               `json:"revision_relation,omitempty"`
	Bridge               *WindowTotals        `json:"bridge,omitempty"`
	Git                  *WindowTotals        `json:"git,omitempty"`
	TasksBoth            int                  `json:"tasks_in_both"`
	TasksBridgeOnly      int                  `json:"tasks_bridge_only"`
	TasksGitOnly         int                  `json:"tasks_git_only"`
	TaskTitleDifferences int                  `json:"task_title_differences"`
	RecordsBoth          int                  `json:"records_in_both"`
	RecordsBridgeOnly    int                  `json:"records_bridge_only"`
	RecordsGitOnly       int                  `json:"records_git_only"`
	RecordDifferences    int                  `json:"record_differences"`
	StartDifferences     int                  `json:"start_differences"`
	EndDifferences       int                  `json:"end_differences"`
	MetadataDifferences  int                  `json:"metadata_differences"`
	IdentityDifferences  int                  `json:"task_identity_differences"`
	Samples              []RecordDifference   `json:"record_difference_sample,omitempty"`
	Active               string               `json:"active_timer_comparison,omitempty"`
	BridgeLocalTimer     bool                 `json:"bridge_local_timer"`
	BridgeRemoteTimer    bool                 `json:"bridge_remote_timer"`
	GitTimer             bool                 `json:"git_timer"`
	BridgePinnedTask     bool                 `json:"bridge_pinned_task"`
	BridgeRelationships  bool                 `json:"bridge_relationship_metadata"`
	Candidates           *CandidateComparison `json:"candidates,omitempty"`
}

func GitWindow(s ShadowSnapshot, from, end time.Time) WindowTotals {
	totals, _, _ := window(s.Records, from, end)
	return totals
}

// Compare uses the same half-open time range for both sources. Different
// revisions are reported as observations, never as proof of data loss.
func Compare(s ShadowSnapshot, b clockolitime.TransportSnapshot, from, end time.Time) Comparison {
	c := Comparison{Version: ComparisonVersion, GitHead: s.Head, BridgeHead: b.Repository.HeadSHA, BridgeObserved: b.ObservedAt, WindowStart: from, WindowEnd: end}
	if !from.Before(end) {
		c.State = "invalid_window"
		return c
	}
	if b.Repository.StorageLogin != s.Login || b.Repository.Branch != s.Branch || b.Snapshot.Completeness != clockolitime.Complete {
		c.State = "different_storage_scope"
		return c
	}
	switch {
	case s.Head == b.Repository.HeadSHA:
		c.RevisionRelation = "same_git_commit"
	case slices.Contains(s.PersonalHeads, b.Repository.HeadSHA):
		c.RevisionRelation = "previous_verified_git_commit"
	default:
		c.RevisionRelation = "different_revisions_same_branch_login_repository_id_unverified"
	}
	c.State = "compared"
	c.BridgeRelationships = len(b.RelationshipMetadata) != 0
	c.BridgePinnedTask = b.Snapshot.PinnedTask() != nil
	bt, br, bTasks := window(b.Snapshot.Records, from, end)
	gt, gr, gTasks := window(s.Records, from, end)
	c.Bridge, c.Git = &bt, &gt
	for key, record := range bTasks {
		if other, ok := gTasks[key]; ok {
			c.TasksBoth++
			if record.Title != other.Title {
				c.TaskTitleDifferences++
			}
		} else {
			c.TasksBridgeOnly++
		}
	}
	c.TasksGitOnly = len(gTasks) - c.TasksBoth

	ids := make([]string, 0, len(br)+len(gr))
	for id := range br {
		ids = append(ids, id)
	}
	for id := range gr {
		if _, ok := br[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		bridge, bok := br[id]
		git, gok := gr[id]
		var fields []string
		switch {
		case !gok:
			c.RecordsBridgeOnly++
			fields = []string{"bridge_only"}
		case !bok:
			c.RecordsGitOnly++
			fields = []string{"git_only"}
		default:
			c.RecordsBoth++
			if !bridge.StartUTC.Equal(git.StartUTC) {
				c.StartDifferences++
				fields = append(fields, "start")
			}
			if !bridge.EndUTC.Equal(git.EndUTC) {
				c.EndDifferences++
				fields = append(fields, "end")
			}
			if bridge.TaskKind != git.TaskKind || bridge.TaskID != git.TaskID || bridge.URL != git.URL {
				c.IdentityDifferences++
				fields = append(fields, "task_identity")
			}
			if bridge.Title != git.Title || bridge.WorkDescription != git.WorkDescription || bridge.Description != git.Description ||
				bridge.ActorKind != git.ActorKind || bridge.ActorID != git.ActorID || bridge.KnownMS != git.KnownMS {
				c.MetadataDifferences++
				fields = append(fields, "metadata")
			}
		}
		if len(fields) > 0 {
			c.RecordDifferences++
			if len(c.Samples) < 24 {
				c.Samples = append(c.Samples, RecordDifference{ID: id, Fields: fields})
			}
		}
	}
	local, remote := b.Provisional.Local, b.RemoteTimer
	if remote == nil {
		remote = b.Provisional.Remote
	}
	c.BridgeLocalTimer, c.BridgeRemoteTimer, c.GitTimer = local != nil, remote != nil, s.Active != nil
	switch {
	case local != nil && (remote == nil || !sameTimer(local, remote)):
		c.Active = "browser_local_timer_differs"
	case s.Active == nil && remote == nil:
		c.Active = "no_timer_observed"
	case s.Active == nil || remote == nil:
		c.Active = "one_remote_timer_missing"
	case sameTimer(s.Active, remote):
		c.Active = "same_remote_timer"
	default:
		c.Active = "remote_timer_differs"
	}
	if c.RecordDifferences != 0 {
		if c.RevisionRelation == "same_git_commit" {
			c.State = "same_revision_record_discrepancy"
		} else {
			c.State = "different_revisions_record_discrepancy"
		}
	}
	return c
}

func sameTimer(a, b *clockolitime.Record) bool {
	return a.ID == b.ID && a.TaskID == b.TaskID && a.TaskKind == b.TaskKind && a.URL == b.URL &&
		a.ActorKind == b.ActorKind && a.ActorID == b.ActorID && a.StartUTC.Equal(b.StartUTC)
}

func window(records []clockolitime.Record, from, end time.Time) (WindowTotals, map[string]clockolitime.Record, map[string]clockolitime.Record) {
	var out WindowTotals
	byID := make(map[string]clockolitime.Record)
	tasks := make(map[string]clockolitime.Record)
	identities, repositories := map[string]bool{}, map[string]bool{}
	for _, r := range records {
		if out.Oldest == nil || r.StartUTC.Before(*out.Oldest) {
			stamp := r.StartUTC
			out.Oldest = &stamp
		}
		if out.Newest == nil || r.EndUTC.After(*out.Newest) {
			stamp := r.EndUTC
			out.Newest = &stamp
		}
		if !r.StartUTC.Before(end) || !r.EndUTC.After(from) {
			continue
		}
		start, stop := maxTime(r.StartUTC, from), minTime(r.EndUTC, end)
		out.HumanMS += stop.Sub(start).Milliseconds()
		byID[r.ID] = r
		key := r.TaskKind + "\x00" + r.TaskID
		if prior, ok := tasks[key]; !ok || prior.StartUTC.Before(r.StartUTC) ||
			prior.StartUTC.Equal(r.StartUTC) && prior.ID < r.ID {
			tasks[key] = r
		}
		if r.URL != "" {
			identities[r.URL] = true
			if u, err := url.Parse(r.URL); err == nil && u.Hostname() == "github.com" {
				parts := strings.Split(strings.Trim(u.Path, "/"), "/")
				if len(parts) >= 2 {
					repositories[strings.ToLower(parts[0]+"/"+parts[1])] = true
				}
			}
		}
	}
	out.Records, out.Tasks, out.CanonicalTasks, out.Repositories = len(byID), len(tasks), len(identities), len(repositories)
	return out, byID, tasks
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
