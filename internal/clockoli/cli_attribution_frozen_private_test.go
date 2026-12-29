package clockoli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/clockolitime"
)

// This optional private regression consumes only an existing frozen response.
// It never opens the reference labels, native logs, or a provider executable.
func TestFrozenValidatedBatchOutboxReplay(t *testing.T) {
	root := os.Getenv("PORT_SEALED_OUTPUT")
	if root == "" {
		t.Skip("private frozen port output not configured")
	}
	wire, err := runPrivateJSON(filepath.Join(root, "batch", "provider-wire-stdin.txt"))
	if err != nil {
		t.Fatal(err)
	}
	cases, err := attributionprovider.ValidateBatchWire(wire)
	if err != nil {
		t.Fatal("frozen provider wire invalid")
	}
	raw, err := runPrivateJSON(filepath.Join(root, "batch", "validated-results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record portBatchRecord
	if json.Unmarshal(raw, &record) != nil || record.Invocations != 1 || len(record.Results) != len(cases) {
		t.Fatal("frozen validated response invalid")
	}
	hash := sha256.Sum256(wire)
	if record.WireSHA256 != hex.EncodeToString(hash[:]) {
		t.Fatal("frozen response does not bind exact wire")
	}
	encoded, _ := json.Marshal(struct {
		Results []attributionprovider.BatchDecision `json:"results"`
	}{record.Results})
	if _, err := attributionprovider.DecodeBatchResponse(encoded, cases); err != nil {
		t.Fatal("frozen response failed case/option validation")
	}
	private := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: private, DBPath: filepath.Join(private, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	contextID := store.ScopedID("frozen-outbox-test", record.WireSHA256)
	batch := activitystore.AttributionBatch{ID: store.ScopedID("frozen-invocation-test", contextID, record.Model), ContextID: contextID, ModelID: record.Model, PromptVersion: portPromptVersion, InputTokens: record.InputTokens, OutputTokens: record.OutputTokens}
	ids := map[string]string{}
	urls := map[string]string{}
	aliases := map[string]string{}
	scopeID := store.ScopedID("clockoli-time-scope", "local:fixture", "tester", "human", "github:123")
	for i, c := range cases {
		if c.ID != record.Results[i].ID {
			t.Fatal("frozen case order differs")
		}
		selected := map[string]bool{}
		for _, id := range record.Results[i].SelectedTaskIDs {
			selected[id] = true
		}
		item := activitystore.AttributionBatchCase{ID: store.ScopedID("frozen-case-test", c.ID)}
		for _, alias := range c.TaskOptions {
			id := ids[alias]
			if id == "" {
				url := fmt.Sprintf("https://github.com/acme/foo/issues/%d", len(ids)+1000)
				urls[alias] = url
				aliases[alias] = runPreparationTaskAlias(url)
				id = store.ScopedID("clockoli-time-task", scopeID, "github_issue", "url:"+url)
				ids[alias] = id
				if _, err := store.UpsertAttributionTask(ctx, activitystore.AttributionTask{ID: id, Text: "synthetic test task"}, 0); err != nil {
					t.Fatal(err)
				}
			}
			choice := store.ScopedID("frozen-abstention-test", item.ID, id)
			if selected[alias] {
				choice = id
			}
			item.Offers = append(item.Offers, activitystore.AttributionBatchOffer{TaskID: id, TaskRevision: 1, ChoiceID: choice})
		}
		batch.Cases = append(batch.Cases, item)
	}
	if err := store.SaveAttributionBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if len(ids) > 255 {
		t.Fatal("synthetic record ID capacity exceeded")
	}
	records := make([]clockolitime.Record, 0, len(ids))
	keys := make([]string, 0, len(ids))
	for alias := range ids {
		keys = append(keys, alias)
	}
	sort.Strings(keys)
	for i, alias := range keys {
		start := time.UnixMilli(1000000 + int64(i)*3600000).UTC()
		records = append(records, clockolitime.Record{ID: fmt.Sprintf("01K3X7Q8N8F4J7R2JQZ5AK%04X", i), ActorKind: "human", ActorID: "github:123", TaskKind: "github_issue", TaskID: "url:" + urls[alias], URL: urls[alias], Title: "synthetic task", StartUTC: start, EndUTC: start.Add(30 * time.Minute)})
	}
	if err := store.ImportClockoliSnapshot(ctx, activitystore.TimeImportScope{Destination: "local:fixture", StorageLogin: "tester", ActorKind: "human", ActorID: "github:123", CompleteIndexValidated: true}, clockolitime.AttributionSnapshot{Completeness: clockolitime.Complete, Records: records}); err != nil {
		t.Fatal(err)
	}
	sourceID, err := store.SourceID("hermes", "jsonl", filepath.Join(private, "synthetic.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	sessionID := store.ScopedID("frozen-synthetic-session", "one")
	turnID := store.ScopedID("frozen-synthetic-turn", "one")
	sourceBatch := activitystore.Batch{Source: activitystore.Source{ID: sourceID, Harness: "hermes", Type: "jsonl", Generation: 1, Offset: 42, SourceSize: 42, Fingerprint: record.WireSHA256, Status: "complete"}, Sessions: []activitystore.Session{{ID: sessionID}}, Turns: []activitystore.Turn{{ID: turnID, SessionID: sessionID}}, Outcome: activitystore.ScanOutcome{Status: "complete"}}
	evidence := map[string]PortActivityEvidence{}
	for i, c := range cases {
		id := store.ScopedID("frozen-synthetic-evidence", c.ID)
		sourceBatch.Observations = append(sourceBatch.Observations, activitystore.Observation{ID: id, SessionID: sessionID, TurnID: turnID, Kind: "message", Role: "user", TimestampMS: int64(100 + i)})
		evidence[c.ID] = PortActivityEvidence{ID: id, SourceID: sourceID}
	}
	if err := store.Apply(ctx, sourceBatch); err != nil {
		t.Fatal(err)
	}
	cursor, complete, err := store.Cursor(ctx, sourceID)
	if err != nil || !complete {
		t.Fatal("synthetic source incomplete")
	}
	for key, v := range evidence {
		v.Cursor = cursor
		evidence[key] = v
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = activitystore.OpenExistingWritable(ctx, activitystore.Options{ConfigDir: private, DBPath: filepath.Join(private, "activity.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SaveAttributionBatch(ctx, batch); err != nil {
		t.Fatal("identical frozen replay failed")
	}
	tasks := map[string]PortTaskEvidence{}
	catalog := []map[string]string{}
	for _, old := range keys {
		tasks[aliases[old]] = PortTaskEvidence{URL: urls[old], TaskID: ids[old], Revision: 1}
		catalog = append(catalog, map[string]string{"id": aliases[old], "url": urls[old]})
	}
	traceOffers := map[string]map[string]map[string]string{}
	draftCases := []map[string]any{}
	remapped := make([]attributionprovider.BatchDecision, len(record.Results))
	for i, c := range cases {
		options := []string{}
		traceOffers[c.ID] = map[string]map[string]string{}
		for _, old := range c.TaskOptions {
			options = append(options, aliases[old])
			traceOffers[c.ID][aliases[old]] = map[string]string{"status": "model_candidate"}
		}
		draftCases = append(draftCases, map[string]any{"case_id": c.ID, "task_options": options})
		remapped[i] = record.Results[i]
		remapped[i].SelectedTaskIDs = append([]string{}, record.Results[i].SelectedTaskIDs...)
		for j, old := range remapped[i].SelectedTaskIDs {
			remapped[i].SelectedTaskIDs[j] = aliases[old]
		}
		sort.Strings(remapped[i].SelectedTaskIDs)
	}
	draft, _ := json.Marshal(map[string]any{"version": 4, "task_catalog": catalog, "cases": draftCases})
	trace, _ := json.Marshal(map[string]any{"version": 4, "offers": traceOffers, "deterministic": []any{}})
	remappedCases := make([]attributionprovider.BatchCase, len(cases))
	for i, c := range cases {
		remappedCases[i] = attributionprovider.BatchCase{ID: c.ID}
		for _, old := range c.TaskOptions {
			remappedCases[i].TaskOptions = append(remappedCases[i].TaskOptions, aliases[old])
		}
	}
	encodedRemap, _ := json.Marshal(map[string]any{"results": remapped})
	if _, err := attributionprovider.DecodeBatchResponse(encodedRemap, remappedCases); err != nil {
		t.Fatal("remapped frozen response invalid: ", err)
	}
	rows, err := TranslatePortDecisions(store, PortDecisionTranslation{Draft: draft, Trace: trace, Results: remapped, Tasks: tasks, Evidence: evidence, ScopeID: scopeID, ScopeRevision: 1, ModelID: record.Model, PromptVersion: portPromptVersion, AlgorithmVersion: "python-port-v4", BatchContextID: contextID, InvocationID: batch.ID})
	if err != nil {
		t.Fatal("frozen validated decisions failed translation:", err)
	}
	for i := 0; i < len(rows); i += 100 {
		end := i + 100
		if end > len(rows) {
			end = len(rows)
		}
		if err := store.PublishReconciliationBatch(ctx, scopeID, rows[i:end], 0); err != nil {
			t.Fatal("frozen publication failed:", err)
		}
	}
	for i := 0; i < len(rows); i += 100 {
		end := i + 100
		if end > len(rows) {
			end = len(rows)
		}
		if err := store.PublishReconciliationBatch(ctx, scopeID, rows[i:end], 0); err != nil {
			t.Fatal("frozen publication replay failed:", err)
		}
	}
	published, more, err := store.ListReconciliationDecisions(ctx, scopeID, 100)
	if err != nil || more || len(published) != len(rows) {
		t.Fatalf("frozen decisions not recovered: rows=%d want=%d", len(published), len(rows))
	}
	selected, linked := 0, 0
	for _, result := range record.Results {
		selected += len(result.SelectedTaskIDs)
	}
	for _, row := range published {
		if row.Outcome == "linked" {
			linked++
		}
	}
	if linked != selected {
		t.Fatalf("frozen choices changed in publication: linked=%d want=%d", linked, selected)
	}
	query := batch
	query.Cases = make([]activitystore.AttributionBatchCase, len(batch.Cases))
	for i, c := range batch.Cases {
		query.Cases[i] = activitystore.AttributionBatchCase{ID: c.ID, Offers: make([]activitystore.AttributionBatchOffer, len(c.Offers))}
		for j, offer := range c.Offers {
			query.Cases[i].Offers[j] = activitystore.AttributionBatchOffer{TaskID: offer.TaskID, TaskRevision: offer.TaskRevision}
		}
	}
	stored, found, err := store.ReadAttributionBatch(ctx, query)
	if err != nil || !found || stored.InputTokens != record.InputTokens || stored.OutputTokens != record.OutputTokens || len(stored.Cases) != len(cases) {
		t.Fatal("frozen batch not recovered after restart")
	}
	for i, c := range stored.Cases {
		for j, offer := range c.Offers {
			if offer.ChoiceID != batch.Cases[i].Offers[j].ChoiceID {
				t.Fatal("frozen selection changed on replay")
			}
		}
	}
	read, err := sql.Open("sqlite", filepath.Join(private, "activity.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	var n int
	if err := read.QueryRow(`select count(*) from attribution_usage where id=?`, batch.ID).Scan(&n); err != nil || n != 1 {
		t.Fatal("frozen batch usage was not persisted exactly once")
	}
}
