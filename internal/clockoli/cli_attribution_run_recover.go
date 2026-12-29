package clockoli

import (
	"encoding/json"
	"errors"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributionprovider"
)

// Recover only exact persisted choices. Confidence and reason were not stored
// by the historical outbox: these enum values satisfy the transport validator
// but are not presented as recovered provider claims or used for publication.
func recoverAttributionBatch(store *activitystore.Store, stored activitystore.AttributionBatch, cases []attributionprovider.BatchCase, tasks map[string]PortTaskEvidence, wireSHA string) (portBatchRecord, error) {
	if store == nil || len(stored.Cases) != len(cases) || len(cases) == 0 || !portDigest(wireSHA) {
		return portBatchRecord{}, errors.New("persisted batch cannot be reconstructed")
	}
	record := portBatchRecord{WireSHA256: wireSHA, Model: stored.ModelID, Invocations: 1, InputTokens: stored.InputTokens, OutputTokens: stored.OutputTokens}
	for i, c := range cases {
		item := stored.Cases[i]
		if item.ID != store.ScopedID("python-port-case-v4", c.ID) || len(item.Offers) != len(c.TaskOptions) {
			return portBatchRecord{}, errors.New("persisted batch case differs")
		}
		selection := []string{}
		for j, alias := range c.TaskOptions {
			task, ok := tasks[alias]
			if !ok || item.Offers[j].TaskID != task.TaskID || item.Offers[j].TaskRevision != task.Revision {
				return portBatchRecord{}, errors.New("persisted batch offer differs")
			}
			switch item.Offers[j].ChoiceID {
			case task.TaskID:
				selection = append(selection, alias)
			case store.ScopedID("python-port-abstain-v4", stored.ContextID, item.ID, task.TaskID):
			default:
				return portBatchRecord{}, errors.New("persisted batch choice invalid")
			}
		}
		decision := attributionprovider.BatchDecision{ID: c.ID, SelectedTaskIDs: selection, Confidence: "abstain", ReasonCode: "insufficient"}
		if len(selection) > 0 {
			decision.Confidence, decision.ReasonCode = "high", "contextual_work"
		}
		record.Results = append(record.Results, decision)
	}
	encoded, _ := json.Marshal(struct {
		Results []attributionprovider.BatchDecision `json:"results"`
	}{record.Results})
	if _, err := attributionprovider.DecodeBatchResponse(encoded, cases); err != nil {
		return portBatchRecord{}, errors.New("persisted batch decisions invalid")
	}
	return record, nil
}
