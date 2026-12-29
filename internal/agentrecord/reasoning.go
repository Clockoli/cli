package agentrecord

import (
	"encoding/json"
	"regexp"
)

const (
	TurnContext  = "turn-context"
	APIRequest   = "api-request"
	WorkerLaunch = "worker-launch"
)

// ReasoningConfig records native configured settings for an identified model.
// It does not describe independently measured reasoning intensity.
type ReasoningConfig struct {
	Evidence string `json:"evidence"`
	Effort   string `json:"effort,omitempty"`
}

var reasoningSetting = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,31}$`)

func (c *ReasoningConfig) Valid() bool {
	return c != nil && (c.Evidence == TurnContext || c.Evidence == APIRequest || c.Evidence == WorkerLaunch) && reasoningSetting.MatchString(c.Effort)
}

// UnmarshalJSON keeps optional future or malformed metadata from invalidating
// the enclosing usage or request. The enclosing reader validates core fields.
func (c *ReasoningConfig) UnmarshalJSON(raw []byte) error {
	type wire ReasoningConfig
	var parsed wire
	*c = ReasoningConfig{}
	if json.Unmarshal(raw, &parsed) == nil {
		*c = ReasoningConfig(parsed)
	}
	return nil
}
