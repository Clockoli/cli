package clockoli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

// The subset wire keeps the complete catalog and relationship graph. Every
// case key therefore binds those provider-visible inputs, even when a task is
// not offered or an edge does not touch an offered task. Only other cases may
// change without invalidating this case.
func incrementalCaseKeys(wire []byte) (map[string]string, error) {
	cases, err := attributionprovider.ValidateBatchWire(wire)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Version           int             `json:"version"`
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
	for _, c := range payload.Cases {
		canonical, err := json.Marshal(struct {
			Version           int
			Instruction       string
			Activity          json.RawMessage
			TaskOptions       []string
			TaskCatalog       json.RawMessage
			TaskRelationships json.RawMessage
		}{payload.Version, payload.Instruction, c.Activity, c.TaskOptions, payload.TaskCatalog, payload.TaskRelationships})
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(canonical)
		result[c.ID] = hex.EncodeToString(digest[:])
	}
	return result, nil
}
