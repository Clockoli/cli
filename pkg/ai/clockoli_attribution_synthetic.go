package ai

import "strings"

// syntheticHermesUser excludes known copied or generated user-role wrappers.
// It is shared by the Codex JSONL and Hermes SQLite readers on every target.
func syntheticHermesUser(s string) bool {
	s = strings.TrimSpace(strings.ToLower(s))
	for _, prefix := range []string{"[system:", "# agents.md instructions", "[your active task list was preserved across context compression]", "[context compression", "[delegation", "[relay"} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}
