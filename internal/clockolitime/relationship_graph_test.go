package clockolitime

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestVerifiedRelationshipGraphFromSealedMetadata(t *testing.T) {
	issue := "https://github.com/acme/foo/issues/123"
	pr := "https://github.com/acme/foo/pull/124"
	snapshot := TransportSnapshot{Snapshot: AttributionSnapshot{Records: []Record{
		{TaskKind: "github_issue", URL: issue, Description: "Closes " + pr},
		{TaskKind: "github_pr", URL: pr},
	}}}
	graph, err := VerifiedRelationshipGraph(snapshot)
	if err != nil || string(graph) != `{"nodes":[],"edges":[]}` {
		t.Fatalf("unverified description became graph: %s %v", graph, err)
	}
	snapshot.RelationshipMetadata = []byte(`{"version":1,"nodes":[{"url":"` + issue + `","body_excerpt":"Fix synthetic retry","metadata_retrieved_at_utc":"2026-08-27T00:00:00Z"}],"edges":[{"from":"` + pr + `","to":"` + issue + `","kind":"closes","first_known_at":"2026-08-26T00:00:00Z","source":"github","verified":true}]}` + "\n")
	graph, err = VerifiedRelationshipGraph(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Nodes []struct {
			URL  string `json:"url"`
			Body string `json:"body_excerpt"`
		} `json:"nodes"`
		Edges []struct {
			From  string `json:"from"`
			To    string `json:"to"`
			Kind  string `json:"kind"`
			First string `json:"first_known_at"`
		} `json:"edges"`
	}
	if json.Unmarshal(graph, &got) != nil || len(got.Nodes) != 1 || got.Nodes[0].Body != "Fix synthetic retry" || len(got.Edges) != 1 || got.Edges[0].From != pr || got.Edges[0].To != issue || got.Edges[0].Kind != "closes" || got.Edges[0].First != "2026-08-26T00:00:00Z" {
		t.Fatalf("verified graph lost direction or provenance: %s", graph)
	}
	conflicting := snapshot
	conflicting.Snapshot.Records = append(append([]Record{}, snapshot.Snapshot.Records...),
		Record{TaskKind: "github_issue", TaskID: "native:other", URL: issue})
	conflicting.Snapshot.Records[0].TaskID = "native:first"
	if _, err := VerifiedRelationshipGraph(conflicting); err == nil {
		t.Fatal("accepted graph whose URL aliases distinct task identities")
	}
	for name, malformed := range map[string]string{
		"unverified":            strings.Replace(string(snapshot.RelationshipMetadata), `"verified":true`, `"verified":false`, 1),
		"unknown source":        strings.Replace(string(snapshot.RelationshipMetadata), `"source":"github"`, `"source":"local"`, 1),
		"unknown endpoint":      strings.Replace(string(snapshot.RelationshipMetadata), pr, "https://github.com/acme/foo/pull/999", 1),
		"noncanonical endpoint": strings.Replace(string(snapshot.RelationshipMetadata), pr, pr+"/commits", 1),
		"invalid timestamp":     strings.Replace(string(snapshot.RelationshipMetadata), "2026-08-26T00:00:00Z", "tomorrow", 1),
		"duplicate key":         strings.Replace(string(snapshot.RelationshipMetadata), `"verified":true`, `"verified":true,"verified":true`, 1),
		"unknown field":         strings.Replace(string(snapshot.RelationshipMetadata), `"verified":true`, `"verified":true,"token":"secret"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			snapshot.RelationshipMetadata = []byte(malformed)
			if _, err := VerifiedRelationshipGraph(snapshot); err == nil {
				t.Fatal("accepted unverified graph")
			}
		})
	}
}
