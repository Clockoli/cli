package clockoli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

// Bind each compact case to its offered titles and relationship edges.
// The frozen format retains its original whole-catalog cache contract.
func incrementalCaseKeys(wire []byte) (map[string]string, error) {
	cases, err := attributionprovider.ValidateBatchWire(wire)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Version int `json:"version"`

		Instruction       string          `json:"instruction"`
		TaskCatalog       json.RawMessage `json:"task_catalog"`
		TaskRelationships json.RawMessage `json:"task_relationships"`
		Cases             []struct {
			ID          string          `json:"case_id"`
			Activity    json.RawMessage `json:"activity"`
			TaskOptions []string        `json:"task_options"`
		} `json:"cases"`
	}
	if err = json.Unmarshal(wire[len(attributionprovider.BatchPreamble):], &payload); err != nil {
		return nil, err
	}
	if len(cases) != len(payload.Cases) {
		return nil, errors.New("invalid case count")
	}
	result := make(map[string]string, len(cases))
	var projected map[string]any
	var rawCases []any
	if generalProjectedCatalog(payload.TaskCatalog) {
		if json.Unmarshal(wire[len(attributionprovider.BatchPreamble):], &projected) != nil {
			return nil, errors.New("invalid projected incremental wire")
		}
		rawCases, _ = projected["cases"].([]any)
		if len(rawCases) != len(payload.Cases) {
			return nil, errors.New("invalid projected cases")
		}
	}
	for i, c := range payload.Cases {
		catalog, relationships := payload.TaskCatalog, payload.TaskRelationships
		if projected != nil {
			one := make(map[string]any, len(projected))
			for key, value := range projected {
				one[key] = value
			}
			one["cases"] = []any{rawCases[i]}
			minimal, err := generalProviderProjection(one)
			if err != nil {
				return nil, err
			}
			catalog, err = json.Marshal(minimal["task_catalog"])
			if err != nil {
				return nil, err
			}
			relationships, err = json.Marshal(minimal["task_relationships"])
			if err != nil {
				return nil, err
			}
		}
		canonical, err := json.Marshal(struct {
			Version           int
			Instruction       string
			Activity          json.RawMessage
			TaskOptions       []string
			TaskCatalog       json.RawMessage
			TaskRelationships json.RawMessage
		}{payload.Version, payload.Instruction, c.Activity, c.TaskOptions, catalog, relationships})
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(canonical)
		result[c.ID] = hex.EncodeToString(digest[:])
	}
	return result, nil
}
