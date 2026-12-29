package attribution

import "testing"

func TestVerifiedDirectedOneHopRelationshipsRankOnlyIndependentCandidates(t *testing.T) {
	root := Task{ID: "root", URL: "https://github.com/acme/api/issues/12", Repository: "acme/api", CreatedMS: 2000, Relationships: []Relationship{
		{TaskID: "neighbor", Type: "references", Source: "github", Verified: true, ObservedMS: 3000, Strength: 1},
		{TaskID: "unrelated", Type: "references", Source: "github", Verified: true, ObservedMS: 3000, Strength: 1},
		{TaskID: "future", Type: "references", Source: "github", Verified: true, ObservedMS: 9000, Strength: 1},
		{TaskID: "unverified", Type: "references", Source: "github", Verified: false, ObservedMS: 3000, Strength: 1},
		{TaskID: "other-source", Type: "references", Source: "text", Verified: true, ObservedMS: 3000, Strength: 1},
	}}
	tasks := []Task{root, {ID: "neighbor", Title: "repair queue", Repository: "other/repo", CreatedMS: 7000}, {ID: "unrelated", Title: "other topic"}, {ID: "future", Title: "repair queue"}, {ID: "unverified", Title: "repair queue"}, {ID: "other-source", Title: "repair queue"}}
	a := Activity{ID: "a", TimestampMS: 5000, RequestChunks: []string{"Please fix https://github.com/acme/api/issues/12; repair queue"}}
	got, _, err := Rank(tasks, []Activity{a}, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	scores := map[string]Candidate{}
	for _, c := range got {
		scores[c.TaskID] = c
	}
	if _, ok := scores["unrelated"]; ok {
		t.Fatal("neighbor with no own evidence automatically attributed")
	}
	linked := scores["neighbor"]
	if linked.Score <= scores["future"].Score || linked.Score <= scores["unverified"].Score || linked.Score <= scores["other-source"].Score {
		t.Fatalf("verified relationship failed to rank: %+v", scores)
	}
	found := false
	for _, e := range linked.Evidence {
		if e == "verified_github_relationship" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing categorical provenance %+v", linked)
	}
	if _, ok := scores["root"]; !ok {
		t.Fatal("source exact missing")
	}
}

func TestRelationshipDirectionAndNoMultiHop(t *testing.T) {
	tasks := []Task{{ID: "root", URL: "https://github.com/acme/api/issues/12", Relationships: []Relationship{{TaskID: "mid", Type: "references", Source: "github", Verified: true, ObservedMS: 1, Strength: 1}}}, {ID: "mid", Title: "repair queue", Relationships: []Relationship{{TaskID: "leaf", Type: "references", Source: "github", Verified: true, ObservedMS: 1, Strength: 1}}}, {ID: "leaf", Title: "repair queue"}}
	a := Activity{ID: "a", TimestampMS: 2, RequestChunks: []string{"Please fix https://github.com/acme/api/issues/12; repair queue"}}
	got, _, err := Rank(tasks, []Activity{a}, nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got {
		if c.TaskID == "leaf" {
			for _, e := range c.Evidence {
				if e == "verified_github_relationship" {
					t.Fatal("multi-hop propagation")
				}
			}
		}
	}
}
