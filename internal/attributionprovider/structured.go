package attributionprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
)

type StructuredRunner interface {
	RunStructured(context.Context, BatchRequest, []byte) (StructuredResult, error)
}
type StructuredResult struct {
	Response, Events []byte
	Usage            BatchResult
}

func restrictedArgs(args []string) []string {
	args = append(args[:len(args)-1], "-c", `web_search="disabled"`, "-c", "project_doc_max_bytes=0")
	for _, name := range []string{"shell_tool", "unified_exec", "view_image", "multi_agent", "apps", "plugins", "hooks", "browser_use", "computer_use", "image_generation", "shell_snapshot", "goals", "code_mode_host", "unbounded_connection_retries"} {
		args = append(args, "--disable", name)
	}
	return append(args, "-")
}
func (p Provider) RunStructured(ctx context.Context, r BatchRequest, schema []byte) (StructuredResult, error) {
	if !r.Consent {
		return StructuredResult{}, ErrConsentRequired
	}
	_, data, found := bytes.Cut(r.Prompt, []byte("DATA:\n"))
	if !found || len(r.Prompt) > maxBatchBytes || checkJSON(data, true) != nil || !UniqueJSON(schema) {
		return StructuredResult{}, ErrInvalidRequest
	}
	var result StructuredResult
	usage, err := p.invoke(ctx, r, schema, true, func(events []byte) (BatchResult, error) {
		// Retain bounded local output for diagnostics if transport succeeded but
		// the structured result failed validation. No decision is returned.
		result.Events = bytes.Clone(events)
		parsed, decodeErr := StructuredEvents(events)
		if decodeErr != nil {
			return BatchResult{}, decodeErr
		}
		result = parsed
		return result.Usage, nil
	})
	if err == nil {
		result.Usage = usage
	}
	return result, err
}

// StructuredEvents accepts only a single assistant answer and usage receipt.
// Disabling the code host may produce a diagnostic before the turn starts.
func StructuredEvents(events []byte) (StructuredResult, error) {
	var result StructuredResult
	fail := func() (StructuredResult, error) { return StructuredResult{}, ErrInvalidOutput }
	if len(events) > maxBatchBytes {
		return fail()
	}
	state := 0
	for _, line := range bytes.Split(bytes.TrimSpace(events), []byte("\n")) {
		var e event
		if checkJSON(line, false) != nil || json.Unmarshal(line, &e) != nil {
			return fail()
		}
		switch e.Type {
		case "thread.started":
			if state != 0 {
				return fail()
			}
			state = 1
		case "turn.started":
			if state != 1 {
				return fail()
			}
			state = 2
		case "item.completed":
			if state == 1 && e.Item.Type == "error" {
				var d struct{ Item struct{ Message string } }
				if json.Unmarshal(line, &d) == nil && strings.HasPrefix(d.Item.Message, "Code Mode is unavailable because code-mode host is disabled.") {
					continue
				}
			}
			if state != 2 || e.Item.Type != "agent_message" || !UniqueJSON([]byte(e.Item.Text)) {
				return fail()
			}
			result.Response = []byte(e.Item.Text)
			state = 3
		case "turn.completed":
			u := e.Usage
			if state != 3 || u.InputTokens == nil || u.OutputTokens == nil || *u.InputTokens < 0 || *u.OutputTokens < 0 || u.CachedInputTokens != nil && (*u.CachedInputTokens < 0 || *u.CachedInputTokens > *u.InputTokens) {
				return fail()
			}
			result.Usage = BatchResult{InputTokens: *u.InputTokens, OutputTokens: *u.OutputTokens, CachedInputTokens: u.CachedInputTokens}
			state = 4
		case "error", "turn.failed":
			return StructuredResult{}, ErrFailed
		default:
			return fail()
		}
	}
	if state != 4 {
		return fail()
	}
	result.Events = bytes.Clone(events)
	return result, nil
}
