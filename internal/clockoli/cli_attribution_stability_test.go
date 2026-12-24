package clockoli

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
	"github.com/Clockoli/cli/internal/clockolitime"
)

func TestReplayRequiresOwnNativeDependencyChain(t *testing.T) {
	prev := projectedRequest{Agent: "codex", Chunks: "instruction", Turn: "A", Logical: "chat", Prior: "[]"}
	msg := projectedRequest{Agent: "codex", Chunks: "continue", Turn: "B", Logical: "chat", Prior: `["a"]`}
	old := requestIndex{"a": prev, "b": msg}
	msg.Prior = `["renamed"]`
	current := requestIndex{"renamed": prev, "more": msg, "other": prev}
	if !sameNativeRequest(old, current, "b", "more") {
		t.Fatal("append changed aliases")
	}
	for _, key := range []string{"renamed", "more"} {
		v := current[key]
		changed := v
		changed.Chunks = "different"
		current[key] = changed
		if sameNativeRequest(old, current, "b", "more") {
			t.Fatal("changed native projection reused")
		}
		delete(current, key)
		if sameNativeRequest(old, current, "b", "more") {
			t.Fatal("missing native row reused")
		}
		current[key] = v
	}
}
func TestReplayRequiresIdenticalTaskAndGraphOnTimerAppend(t *testing.T) {
	var a, b taskProjectionProof
	for i, raw := range []string{`{"tasks":{"t":{"url":"same","titles":["task"],"intervals":[{"start":"a","end":"b"}]}}}`, `{"tasks":{"t":{"url":"same","titles":["task"],"intervals":[{"start":"a","end":"b"},{"start":"c","end":"d"}]}}}`} {
		if e := json.Unmarshal([]byte(raw), []*taskProjectionProof{&a, &b}[i]); e != nil {
			t.Fatal(e)
		}
	}
	a.Graph = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	b.Graph = a.Graph
	if !intervalExtension(a, b, "t") || intervalExtension(b, a, "t") {
		t.Fatal("timer-only extension")
	}
	b.Graph = ""
	if intervalExtension(a, b, "t") {
		t.Fatal("unverified graph")
	}
	b.Graph = a.Graph
	b.Tasks["t"].Titles[0] = "changed"
	if intervalExtension(a, b, "t") {
		t.Fatal("changed title")
	}
}
func TestRepeatedHumanIntervalPreservesSemanticTaskRevision(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if e := os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	s, e := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	c := AttributionRunPreparation{Graph: filepath.Join(root, "graph.json"), Destination: "local:fixture", StorageLogin: "dev", ActorKind: "human", ActorID: "github:8"}
	if e = os.WriteFile(c.Graph, []byte(`{"nodes":[],"edges":[]}`), 0600); e != nil {
		t.Fatal(e)
	}
	r := clockolitime.Record{TaskKind: "github_issue", TaskID: "url:https://github.com/acme/foo/issues/2", Title: "fix"}
	id := s.ScopedID("clockoli-time-task", s.ScopedID("clockoli-time-scope", c.Destination, c.StorageLogin, c.ActorKind, c.ActorID), r.TaskKind, r.TaskID)
	var snap clockolitime.AttributionSnapshot
	for i, want := range []int64{1, 1, 2} {
		if i == 2 {
			r.Description = "different"
		}
		snap.Records = append(snap.Records, r)
		if e = runPreparationTasks(ctx, s, c, snap); e != nil {
			t.Fatal(e)
		}
		if n, _, err := s.AttributionTaskRevision(ctx, id); err != nil || n != want {
			t.Fatalf("revision %d wanted %d", n, want)
		}
	}
}

func TestPriorRetrievalCanReuseOnlyTheIdenticalInsufficientWire(t *testing.T) {
	const hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	var item incrementalEntry
	item.Decision.ReasonCode = "insufficient"
	index := incrementalIndex{Policy: "general-lexical-v3", WireSHA: hash, Entries: map[string]incrementalEntry{"request": item}}
	valid := func() bool { return exactPriorAbstention(generalLexicalAlgorithmVersion, hash, index) }
	if !valid() {
		t.Fatal("same model input unnecessarily charged")
	}
	for _, policy := range []string{"", "other-v3", generalLexicalAlgorithmVersion, "general-lexical-v999"} {
		index.Policy = policy
		if valid() {
			t.Fatal("wrong policy", policy)
		}
	}
	index.Policy = "general-lexical-v3"
	index.WireSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if valid() {
		t.Fatal("changed request reused")
	}
	index.WireSHA = hash
	item.Decision.SelectedTaskIDs = []string{"task"}
	index.Entries["other"] = item
	if valid() {
		t.Fatal("positive result crossed policy")
	}
	item.Decision.SelectedTaskIDs = nil
	item.Decision.ReasonCode = "unrelated"
	index.Entries["other"] = item
	if valid() {
		t.Fatal("unrelated verdict crossed policy")
	}
}

func TestDirectiveUpgradeRetainsOnlyTheCurrentOriginalResult(t *testing.T) {
	const old = "general-lexical-v6"
	if !directivePredecessor("general-lexical-v7", old) || directivePredecessor(old, old) || directivePredecessor("general-lexical-v8", old) || directivePredecessor("general-lexical-v7", "general-lexical-v5") {
		t.Fatal("unsupported policy upgrade")
	}
	row := activitystore.ReconciliationDecision{ID: "id", Category: "semantic", InvocationID: "receipt", Outcome: "linked", Links: []string{"task"}}
	if !keepPublishedDirectiveOwner(row, row) {
		t.Fatal("current original rejected")
	}
	for _, change := range []func(*activitystore.ReconciliationDecision){
		func(x *activitystore.ReconciliationDecision) { x.ID = "" },
		func(x *activitystore.ReconciliationDecision) { x.Category = "explicit" },
		func(x *activitystore.ReconciliationDecision) { x.InvocationID = "different" },
		func(x *activitystore.ReconciliationDecision) { x.Outcome = "abstained" },
		func(x *activitystore.ReconciliationDecision) { x.Links = []string{"other"} },
	} {
		other := row
		change(&other)
		if keepPublishedDirectiveOwner(row, other) {
			t.Fatal("accepted different decision")
		}
	}
}

func TestLegacyCodexProjectionRequiresExactClauses(t *testing.T) {
	parts := make([]string, 55)
	for i := range parts {
		parts[i] = "section-" + string(rune('A'+i))
	}
	parts[9] = "Go"
	old := append([]string{}, parts[:9]...)
	old = append(old, parts[10:21]...)
	old = append(old, parts[44:]...)
	a, _ := json.Marshal(old)
	b, _ := json.Marshal(parts)
	x := projectedRequest{Agent: "codex", Partial: 1, Chunks: string(a)}
	y := projectedRequest{Agent: "codex", Chunks: string(b)}
	if !sameProjection(x, y) {
		t.Fatal("lost unchanged legacy projection")
	}
	y.Turn = "different"
	if sameProjection(x, y) {
		t.Fatal("ignored changed native identity")
	}
	y.Turn = ""
	parts[1] = "changed request"
	b, _ = json.Marshal(parts)
	y.Chunks = string(b)
	if sameProjection(x, y) {
		t.Fatal("ignored changed evidence")
	}
}

// A different collection cutoff changes the Hermes cursor, not the
// instruction. Only the verified case is reusable, never its neighbours.
func TestLiveWindowReceiptIsPerCase(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "private")
	if err := os.MkdirAll(filepath.Join(root, "port"), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, attributionOptions(filepath.Join(root, "activity.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db, err := sql.Open("sqlite", filepath.Join(root, "port", "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE activities(activity_alias,agent,logical_alias,utc,native_start,native_end,native_status,native_turn_alias,title,repository,branch,chunks_json,typed_refs_json,partial,prior_events_json);
 INSERT INTO activities VALUES ('a','hermes','thread','t1',NULL,NULL,'completed',NULL,NULL,NULL,NULL,'["Improve spooler"]','[]',0,'[]'),
 ('b','hermes','thread','t2',NULL,NULL,'completed',NULL,NULL,NULL,NULL,'["Check its tests"]','[]',0,'["a"]');`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := readRequestIndex(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	replay := &stableReplay{current: current, byEvidence: map[string]string{"one": "a", "two": "b"}}
	p := &attributionRunPublication{store: store, live: &attributionsource.HermesInputs{}, selection: AttributionRunPreparation{HermesState: "path"}}
	cursor := activitystore.CursorState{SourceIdentity: "next-day", Status: "complete"}
	p.input.Evidence = map[string]PortActivityEvidence{"a": {ID: "one", SourceID: "src", Cursor: cursor}, "b": {ID: "two", SourceID: "src", Cursor: cursor}}
	ix := incrementalIndex{Workspace: root, Entries: map[string]incrementalEntry{
		"a": {SourceIdentity: "yesterday", SourcePath: "path", SourceID: "src", EvidenceID: "one", Key: "first", Decision: attributionprovider.BatchDecision{ID: "a", SelectedTaskIDs: []string{"choice"}}},
		"b": {SourceIdentity: "yesterday", SourcePath: "path", SourceID: "src", EvidenceID: "two", Key: "second", Decision: attributionprovider.BatchDecision{ID: "b", Confidence: "abstain"}},
	}}
	cases := []attributionprovider.BatchCase{{ID: "b"}, {ID: "a"}}
	keys := map[string]string{"b": "second", "a": "first"}
	check := func(a, b bool) {
		t.Helper()
		got := replay.consider(ctx, p, ix, cases, nil, nil, keys)
		if got["a"] != a || got["b"] != b {
			t.Fatal(got)
		}
	}
	check(true, true)
	keys["a"] = "different-offer"
	check(false, true)
	keys["a"] = "first"
	orig := current["a"]
	changed := orig
	changed.Chunks = "changed"
	current["a"] = changed
	check(false, false)
	current["a"] = orig
	delete(current, "b")
	check(true, false)
	p.selection.HermesState = "unrelated"
	check(false, false)
}
