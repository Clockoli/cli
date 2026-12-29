package attributionparity

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestProjectIdentityIsNotAnAlias(t *testing.T) {
	for _, fixture := range []struct{ owner, repo, number string }{
		{"cobalt-labs", "reef", "712"}, {"amber-yard", "oasis.2_backend", "391"}, {"opera-field", "moss-garden", "867"},
	} {
		url := "https://github.com/" + fixture.owner + "/" + fixture.repo + "/issues/" + fixture.number
		task := map[string]any{"canonical_url": url, "title": "MVP CLI benchmark"}
		k := "task" + fixture.number
		tasks := map[string]any{k: task}
		cat := map[string]taskInfo{k: {URL: url, Intervals: []interval{{"2024-01-01T00:00:00Z", "2024-01-02T00:00:00Z"}}}}
		start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		for _, x := range []struct {
			repo, body string
			allow      bool
		}{
			{fixture.repo, "Please inspect the failing assertion.", true},
			{fixture.owner + "/" + fixture.repo, "retest", true},
			{fixture.repo, "もう一度テストしてください", true},
			{fixture.repo, "Проверь сборку.", true},
			{"someone/" + fixture.repo, "Run MVP CLI benchmark.", false},
			{"spare-" + fixture.repo, "Run MVP CLI benchmark.", false},
			{fixture.repo + "-issues", "Run MVP CLI benchmark.", false},
			{"elsewhere", "Compare " + fixture.repo + " as an example.", false},
			{fixture.repo, "Check " + fixture.repo + " for my personal project.", false},
			{"", "MVP CLI benchmark", false},
		} {
			chunks, _ := json.Marshal([]string{x.body})
			row := activity{Agent: "hermes", Logical: "session", Status: "completed", Repository: sql.NullString{String: x.repo, Valid: x.repo != ""}, Chunks: string(chunks)}
			offers := map[string]map[string]any{}
			activeOffers(map[string]activity{"r": row}, offers, tasks, map[string]continuationEvidence{}, cat, start, start.Add(time.Hour), nil)
			if (offers["r"][k] != nil) != x.allow {
				t.Errorf("%s %v", url, x)
			}
			if x.repo != "" && workCandidate(row, task, map[string]any{"evidence": "verified_continuation"}) != x.allow {
				t.Errorf("continuation %v", x)
			}
		}
		if !strings.HasPrefix(referenceDecision("Review "+url, url, []string{url}, true), "direct_") {
			t.Fatal("renamed directive lost")
		}
	}
}
func TestPrivateSlugRedaction(t *testing.T) {
	for _, slug := range []string{"dune-labs/time-log", "grove/team.private_2"} {
		for _, s := range []string{slug, "https://github.com/" + slug + "/issues/3", "git@github.com:" + slug + ".git"} {
			if strings.Contains(scrubGeneral(s), slug) || strings.Contains(scrub(s), slug) {
				t.Error(s)
			}
		}
	}
}
