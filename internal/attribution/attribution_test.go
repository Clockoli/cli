package attribution

import (
	"strings"
	"testing"
)

func TestRankMultilingualTemporalAndPerTaskBudget(t *testing.T) {
	tasks := []Task{{ID: "ru", Title: "Исправить ошибку синхронизации", Repository: "other/repo", CreatedMS: 3000}, {ID: "en", Title: "Update unrelated dashboard", Repository: "same/repo"}}
	activities := []Activity{{ID: "a", Repository: "same/repo", TimestampMS: 1000, RequestChunks: []string{"Исправить ошибку синхронизации in worker"}}}
	for i := 0; i < 35; i++ {
		activities = append(activities, Activity{ID: "x" + strings.Repeat("x", i+1), TimestampMS: 1000, RequestChunks: []string{"Исправить ошибку синхронизации"}})
	}
	got, report, err := Rank(tasks, activities, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || report.Activities != len(activities) || report.TruncatedTasks != 1 {
		t.Fatalf("candidates=%d report=%+v", len(got), report)
	}
	for _, c := range got {
		if c.TaskID != "ru" {
			t.Fatalf("cross repo and preissue lost: %+v", c)
		}
	}
}
func TestExactOutsideBudgetAndNoLinkPropagation(t *testing.T) {
	tasks := []Task{{ID: "one", URL: "https://github.com/acme/api/issues/42", Title: "API issue", Relationships: []Relationship{{TaskID: "two", Type: "related"}}}, {ID: "two", Title: "Related API issue"}, {ID: "noise", Title: "unrelated"}}
	a := Activity{ID: "a", RequestChunks: []string{"Please fix https://github.com/acme/api/issues/42 today"}, References: []string{"https://github.com/acme/api/issues/42"}}
	got, _, err := Rank(tasks, []Activity{a}, map[string]map[string]int{"a": {"noise": 1}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].TaskID != "one" || got[0].Rank != 1 || got[2].TaskID != "noise" || got[1].Evidence[0] == "direct_url_instruction" {
		t.Fatalf("exact result: %+v", got)
	}
	a.RequestChunks = []string{"See https://github.com/acme/api/issues/42 as background for the other work"}
	if ok, _ := ResolveExact(a, tasks[0]); ok {
		t.Fatal("generic mention promoted")
	}
	a.RequestChunks = []string{"Review the changes in https://github.com/acme/api/issues/42"}
	if ok, _ := ResolveExact(a, tasks[0]); !ok {
		t.Fatal("direct review missed")
	}
	a.RequestChunks = []string{"Please implement this issue"}
	if ok, _ := ResolveExact(a, tasks[0]); !ok {
		t.Fatal("explicit structured reference missed")
	}
	if ok, _ := ResolveExact(a, tasks[1]); ok {
		t.Fatal("linked task inherited reference")
	}
}
func TestMultiTaskPartialAndLongChunks(t *testing.T) {
	tasks := []Task{{ID: "one", Title: "латентность поиска"}, {ID: "two", Title: "cache eviction"}}
	a := Activity{ID: "a", Partial: true, RequestChunks: []string{strings.Repeat("padding ", 4000) + "латентность поиска and cache eviction"}}
	got, r, err := Rank(tasks, []Activity{a}, nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].Partial || !got[1].Partial || r.PartialActivities != 1 {
		t.Fatalf("multi task %+v %+v", got, r)
	}
}
func TestSanitizeDirectUser(t *testing.T) {
	in := "Please fix `cache eviction` when it says \"timeout waiting for lock\" in /Users/alice/private/file.go; email alice@example.com token=sk_test_ABC123 password: abc123 and https://example.com/private?secret=123"
	out := SanitizeDirectUser(in, 240)
	for _, secret := range []string{"/Users/", "alice@", "sk_test_", "abc123", "example.com/private"} {
		if strings.Contains(out, secret) {
			t.Fatalf("leaked %q", secret)
		}
	}
	for _, term := range []string{"cache eviction", "timeout waiting for lock"} {
		if !strings.Contains(out, term) {
			t.Fatalf("lost harmless technical term %q: %q", term, out)
		}
	}
	if len([]rune(SanitizeDirectUser(strings.Repeat("é", 1000), 20))) > 20 {
		t.Fatal("unbounded")
	}
}
func TestTemporalRanksRatherThanFiltersAndPRIdentity(t *testing.T) {
	tasks := []Task{
		{ID: "old", Title: "repair queue", CreatedMS: 1000},
		{ID: "near", Title: "repair queue", CreatedMS: 86401000},
		{ID: "pr", URL: "https://github.com/acme/api/pull/42", Title: "review patch"},
	}
	a := Activity{ID: "a", TimestampMS: 86401000, RequestChunks: []string{"repair queue"}}
	got, _, err := Rank(tasks, []Activity{a}, nil, 2)
	if err != nil || len(got) != 2 || got[0].TaskID != "old" || got[1].TaskID != "near" || got[1].Score <= got[0].Score {
		t.Fatalf("temporal ranking: %+v %v", got, err)
	}
	a.RequestChunks = []string{"Review https://github.com/acme/api/pull/42"}
	if ok, _ := ResolveExact(a, tasks[2]); !ok {
		t.Fatal("exact PR missed")
	}
	a.RequestChunks = []string{"Review https://github.com/acme/api/issues/42"}
	if ok, _ := ResolveExact(a, tasks[2]); ok {
		t.Fatal("issue conflated with PR")
	}
}

func TestBadBudget(t *testing.T) {
	_, _, err := Rank(nil, nil, nil, -1)
	if err == nil {
		t.Fatal("negative budget accepted")
	}
}

func TestExactURLPreservesNonGitHubQueryAndFragmentIdentity(t *testing.T) {
	task := Task{ID: "query-a", URL: "https://example.com/work?view=a#details"}
	for _, different := range []string{
		"https://example.com/work?view=b#details",
		"https://example.com/work?view=a#other",
		"https://example.com/work?view=a",
		"https://example.com/work?view=a#details!",
	} {
		activity := Activity{RequestChunks: []string{"Please fix " + different}}
		if ok, _ := ResolveExact(activity, task); ok {
			t.Fatal("different task URL became an exact instruction")
		}
	}
	if ok, _ := ResolveExact(Activity{RequestChunks: []string{"Please fix " + task.URL}}, task); !ok {
		t.Fatal("identical arbitrary URL lost exact instruction")
	}
	punctuated := Task{ID: "punctuated", URL: "https://example.com/work?view=a!"}
	if ok, _ := ResolveExact(Activity{RequestChunks: []string{"Please fix https://example.com/work?view=a"}}, punctuated); ok {
		t.Fatal("identity-bearing URL punctuation was discarded")
	}
	if ok, _ := ResolveExact(Activity{RequestChunks: []string{"Please fix " + punctuated.URL}}, punctuated); !ok {
		t.Fatal("exact punctuated URL was not recognized")
	}
	issue := Task{ID: "issue", URL: "https://github.com/acme/api/issues/42"}
	if ok, _ := ResolveExact(Activity{RequestChunks: []string{"Please fix https://github.com/acme/api/issues/42?utm_source=test#issuecomment"}}, issue); !ok {
		t.Fatal("GitHub issue URL did not normalize")
	}
}
