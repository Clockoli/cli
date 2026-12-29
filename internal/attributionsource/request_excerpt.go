package attributionsource

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Keep one event per native locator. Block positions determine the order,
// never a second request/turn (or a second owner of the same usage).
func ClaudeText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	list, _ := content.([]any)
	var out []string
	for _, v := range list {
		part, _ := v.(map[string]any)
		if s, ok := part["text"].(string); ok && part["type"] == "text" && part["isMeta"] != true && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n")
}

var wrapper = regexp.MustCompile(`(?is)<(?:system-reminder|tool_result|tool-result|local-command-stdout|local-command-stderr|image|attachment)(?:\s[^>]*)?>.*?</(?:system-reminder|tool_result|tool-result|local-command-stdout|local-command-stderr|image|attachment)\s*>`)
var environment = regexp.MustCompile(`(?is)<environment_context>.*?</environment_context>`)
var quotedHeading = regexp.MustCompile(`(?m)^## "(#[^"\n]{3,200})": [^\n]*$`)

// Instruction only consumes native text. File paths, image bytes, tool
// bodies and attachment contents outside the transcript aren't evidence.
func Instruction(text string) string {
	s := strings.TrimSpace(text)
	if strings.HasPrefix(s, "[{") && strings.HasSuffix(s, "]") {
		var blocks []any
		if json.Unmarshal([]byte(s), &blocks) == nil && len(blocks) > 0 {
			if first, _ := blocks[0].(map[string]any); first["type"] == "text" || first["type"] == "tool_result" || first["type"] == "image" {
				s = ClaudeText(blocks)
			}
		}
	}
	original := s
	s = strings.TrimSpace(wrapper.ReplaceAllString(s, "\n"))
	// Standalone Desktop envelopes retain their native position for replay.
	if mixed := strings.TrimSpace(environment.ReplaceAllString(s, "\n")); mixed != "" {
		s = mixed
	}
	if strings.HasPrefix(s, "# Files mentioned by the user:") || strings.HasPrefix(s, "# Files pasted by the user:") {
		if header, body, ok := strings.Cut(s, "## My request:"); ok {
			body = strings.TrimSpace(body)
			if body == "" {
				return original
			} // inert envelope preserves the native adjacency proof
			if strings.HasPrefix(header, "# Files pasted") {
				if m := quotedHeading.FindAllStringSubmatch(header, 2); len(m) == 1 {
					return m[0][1] + "\n" + body
				}
			}
			return body
		}
	}
	return s
}

// RequestExcerpt is also used to verify the complete canonical projection
// against the selected native event before preparing provider evidence.
func RequestExcerpt(text string) (string, error) {
	return sanitized(Instruction(text), 0, map[string]int{}, map[string]int{})
}
