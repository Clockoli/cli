package clockolitime

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

// VerifiedRelationshipGraph projects only sealed, extension-supplied GitHub
// metadata for canonical Issue/PR tasks already in the complete time snapshot.
// It does not parse descriptions for links, fetch repositories, or assign work.
func VerifiedRelationshipGraph(t TransportSnapshot) ([]byte, error) {
	type node struct {
		URL       string `json:"url"`
		Body      string `json:"body_excerpt"`
		Retrieved string `json:"metadata_retrieved_at_utc"`
	}
	type edge struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Kind  string `json:"kind"`
		First string `json:"first_known_at"`
	}
	result := struct {
		Nodes []node `json:"nodes"`
		Edges []edge `json:"edges"`
	}{Nodes: []node{}, Edges: []edge{}}
	if len(t.RelationshipMetadata) == 0 {
		return json.Marshal(result)
	}
	fail := func() ([]byte, error) { return nil, errors.New("unverified relationship metadata") }
	raw := t.RelationshipMetadata
	if len(raw) > 256<<10 || len(raw) < 2 || raw[len(raw)-1] != '\n' {
		return fail()
	}
	m, err := strictTransportJSON(raw, "version", "nodes", "edges")
	if err != nil || string(m["version"]) != "1" {
		return fail()
	}
	var payload struct {
		Nodes []json.RawMessage `json:"nodes"`
		Edges []json.RawMessage `json:"edges"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.Nodes == nil || payload.Edges == nil || len(payload.Nodes) > 128 || len(payload.Edges) > 256 {
		return fail()
	}
	known := map[string]string{}
	for _, r := range t.Snapshot.Records {
		if (r.TaskKind == "github_issue" || r.TaskKind == "github_pr") && validRelationshipURL(r.URL, r.TaskKind) {
			identity := r.TaskID
			if identity == "" {
				identity = "url:" + r.URL
			}
			if prior, exists := known[r.URL]; exists && prior != identity {
				return fail()
			}
			known[r.URL] = identity
		}
	}
	seenNodes := map[string]bool{}
	for _, item := range payload.Nodes {
		if _, err := strictTransportJSON(item, "url", "body_excerpt", "metadata_retrieved_at_utc"); err != nil {
			return fail()
		}
		var n node
		if json.Unmarshal(item, &n) != nil || known[n.URL] == "" || seenNodes[n.URL] || len(n.Body) > 2400 || n.Retrieved == "" {
			return fail()
		}
		if _, err := stamp(n.Retrieved); err != nil {
			return fail()
		}
		seenNodes[n.URL] = true
		result.Nodes = append(result.Nodes, n)
	}
	seenEdges := map[string]bool{}
	for _, item := range payload.Edges {
		if _, err := strictTransportJSON(item, "from", "to", "kind", "first_known_at", "source", "verified"); err != nil {
			return fail()
		}
		var e struct {
			From     string `json:"from"`
			To       string `json:"to"`
			Kind     string `json:"kind"`
			First    string `json:"first_known_at"`
			Source   string `json:"source"`
			Verified bool   `json:"verified"`
		}
		if json.Unmarshal(item, &e) != nil || known[e.From] == "" || known[e.To] == "" || e.From == e.To || e.Source != "github" || !e.Verified {
			return fail()
		}
		switch e.Kind {
		case "fixes", "closes", "related", "mentions", "references", "review":
		default:
			return fail()
		}
		if _, err := stamp(e.First); err != nil {
			return fail()
		}
		key := e.From + "\x00" + e.To + "\x00" + e.Kind
		if seenEdges[key] {
			return fail()
		}
		seenEdges[key] = true
		result.Edges = append(result.Edges, edge{e.From, e.To, e.Kind, e.First})
	}
	sort.Slice(result.Nodes, func(i, j int) bool { return result.Nodes[i].URL < result.Nodes[j].URL })
	sort.Slice(result.Edges, func(i, j int) bool {
		a, b := result.Edges[i], result.Edges[j]
		return strings.Join([]string{a.From, a.To, a.Kind, a.First}, "\x00") < strings.Join([]string{b.From, b.To, b.Kind, b.First}, "\x00")
	})
	return json.Marshal(result)
}

func validRelationshipURL(value, kind string) bool {
	prefix := "/issues/"
	if kind == "github_pr" {
		prefix = "/pull/"
	}
	if !strings.HasPrefix(value, "https://github.com/") || !strings.Contains(value, prefix) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(value, "https://github.com/"), "/")
	if len(parts) != 4 || parts[0] == "" || parts[1] == "" || parts[2] != strings.Trim(prefix, "/") || parts[3] == "" {
		return false
	}
	for _, r := range parts[3] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return parts[3][0] != '0' && canonicalRelationship(value)
}

func canonicalRelationship(value string) bool {
	got, err := canonical(value)
	return err == nil && got == value
}

// FilterVerifiedRelationshipMetadata retains only previously verified entries
// for tasks still in the current snapshot. Existing observation times survive
// replay. The result is validated again by VerifiedRelationshipGraph.
func FilterVerifiedRelationshipMetadata(raw []byte, records []Record) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	known := map[string]bool{}
	for _, r := range records {
		if validRelationshipURL(r.URL, r.TaskKind) && (r.TaskKind == "github_issue" || r.TaskKind == "github_pr") {
			known[r.URL] = true
		}
	}
	var old struct {
		Version int               `json:"version"`
		Nodes   []json.RawMessage `json:"nodes"`
		Edges   []json.RawMessage `json:"edges"`
	}
	if json.Unmarshal(raw, &old) != nil || old.Version != 1 || old.Nodes == nil || old.Edges == nil {
		return nil, errors.New("invalid cached relationship metadata")
	}
	nodes, edges := []json.RawMessage{}, []json.RawMessage{}
	for _, item := range old.Nodes {
		var node struct{ URL string }
		if json.Unmarshal(item, &node) != nil {
			return nil, errors.New("invalid cached relationship node")
		}
		if known[node.URL] {
			nodes = append(nodes, item)
		}
	}
	for _, item := range old.Edges {
		var edge struct{ From, To string }
		if json.Unmarshal(item, &edge) != nil {
			return nil, errors.New("invalid cached relationship edge")
		}
		if known[edge.From] && known[edge.To] {
			edges = append(edges, item)
		}
	}
	old.Nodes, old.Edges = nodes, edges
	filtered, err := json.Marshal(old)
	return append(filtered, '\n'), err
}
