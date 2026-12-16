package ai

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Unlike genericAIPrompt, which measures activity, only accept a user role
// or an explicit user-input envelope. Never search arbitrary object subtrees
// for prompts: a tool result can contain another complete conversation.
func genericUserText(row map[string]any) string {
	for depth := 0; depth < 4 && row != nil; depth++ {
		if genericHidden(row) {
			return ""
		}
		role := strings.ToLower(genericAIString(row["role"]))
		kind := genericAIKey(genericAIString(row["type"]))
		switch kind {
		case "", "message", "text", "inputtext", "user", "human", "usermessage", "turn.prompt", "turnbegin":
		default:
			return ""
		}
		if role != "" && role != "user" && role != "human" && role != "user_message" {
			return ""
		}
		if kind == "turnbegin" {
			payload, _ := row["payload"].(map[string]any)
			if genericHidden(payload) || payload["role"] != nil {
				return ""
			}
			return genericTextBlocks(payload["user_input"])
		}
		if role != "" || kind == "user" || kind == "human" || kind == "usermessage" || kind == "turn.prompt" || row["is_user_input"] == true || row["isUserInput"] == true {
			for _, key := range []string{"content", "text", "message", "user_input", "userInput", "user_message", "userMessage", "prompt"} {
				if v, ok := row[key]; ok {
					return genericTextBlocks(v)
				}
			}
			return ""
		}
		// Permit the typed message.text envelope (Forge) and message.role
		// envelopes. No fallthrough into arbitrary metadata, results or titles.
		child, ok := genericAIDecodedValue(row["message"]).(map[string]any)
		if !ok && depth > 0 {
			child, _ = row["text"].(map[string]any)
		}
		row = child
	}
	return ""
}

func genericHidden(row map[string]any) bool {
	for _, k := range []string{"ignored", "synthetic", "isMeta", "is_meta", "isSynthetic", "is_synthetic", "tool_call_id", "tool_use_id"} {
		if flag := row[k]; flag != nil && flag != false && flag != int64(0) && flag != float64(0) {
			return true
		}
	}
	return false
}

var genericWrapper = regexp.MustCompile(`(?is)<(?:system-reminder|environment_context|tool_result|tool-result|attachment|image|local-command-stdout|local-command-stderr)\b[^>]*>.*?</(?:system-reminder|environment_context|tool_result|tool-result|attachment|image|local-command-stdout|local-command-stderr)\s*>`)

func genericTextBlocks(value any) string {
	if cached, ok := value.(genericAIJSONText); ok {
		value = cached.decoded
	}
	blocks, ok := value.([]any)
	if !ok {
		blocks = []any{value}
	}
	var text []string
	for _, v := range blocks {
		if m, ok := v.(map[string]any); ok {
			if genericHidden(m) || m["role"] != nil || (m["type"] != "text" && m["type"] != "input_text") {
				continue
			}
			v = m["text"]
		}
		if str, ok := v.(string); ok {
			if part := strings.TrimSpace(genericWrapper.ReplaceAllString(str, "\n")); part != "" && !syntheticHermesUser(part) {
				text = append(text, part)
			}
		}
	}
	return strings.Join(text, "\n")
}

// Keep raw observations. Never turn session snapshots into additive totals,
// infer an execution interval, or count inclusive cache and reasoning twice.
func genericUsage(value any, p genericAIProvider) *LocalActivityUsage {
	counter := func(keys []string) *int64 {
		n, ok := genericAINumericField(value, keys...)
		if !ok || n < 0 {
			return nil
		}
		return &n
	}
	inputs := genericAIInputKeys()
	// A provider's total_tokens alone cannot establish its input usage.
	inputs = slices.DeleteFunc(inputs, func(k string) bool { return k == "total_tokens" })
	u := LocalActivityUsage{
		Semantics: "delta", Input: counter(inputs),
		CachedInput: counter(genericAICachedInputKeys()),
		CacheWrite:  counter(genericAICacheCreationKeys()),
		Output:      counter(genericAIOutputKeys()),
	}
	if p.tokenCounterMode == genericAICumulativeCounters {
		u.Semantics = "cumulative"
	}
	if u.Input == nil && u.CachedInput == nil && u.CacheWrite == nil && u.Output == nil {
		return nil
	}
	return &u
}

// WakaTime searches recursively for token aliases (even "input" and
// "output"). Never let quoted JSON, tool results or past conversations
// become counters, project context or user events for the enclosing message.
func genericNonActivity(row map[string]any) bool {
	if genericHidden(row) {
		return true
	}
	for _, key := range []string{"type", "role"} {
		switch genericAIKey(genericAIString(row[key])) {
		case "toolresult", "tooloutput", "toolresponse", "tool", "functionresult", "system", "developer", "attachment", "image", "reasoning", "thinking":
			return true
		}
	}
	return false
}

func genericMetadata(row map[string]any, depth int) map[string]any {
	if depth > 6 || genericNonActivity(row) {
		return nil
	}
	fields := make(map[string]any, len(row))
	for key, v := range row {
		k := genericAIKey(key)
		switch k {
		case "text":
			// Cline-style usage telemetry is JSON in the text field.
			if row["say"] != "api_req_started" {
				continue
			}
		case "content", "messages", "prompt", "request", "title", "userinput", "usermessage", "arguments", "result", "toolresult", "history", "attachments":
			continue
		}
		switch child := genericAIDecodedValue(v).(type) {
		case []any:
			continue
		case map[string]any:
			if k == "input" || k == "output" {
				continue
			}
			fields[key] = genericMetadata(child, depth+1)
		default:
			if k != "message" && k != "text" {
				fields[key] = v
			}
		}
	}
	return fields
}

// A file or table row can own many messages. Use their original ordinal,
// including skipped blocks. Never project the container as a second message.
func (st *genericStream) values(ctx context.Context, position string, value any) error {
	row, ok := value.(map[string]any)
	if !ok || genericNonActivity(row) {
		return nil
	}
	key := st.provider.containerKey
	if key == "" && row["messages"] != nil && row["role"] == nil && row["type"] == nil {
		key = "messages"
	}
	if key == "" {
		return st.record(position, 0, row, time.Time{})
	}
	values, ok := genericAIDecodedValue(row[key]).([]any)
	if !ok && st.provider.containerKey != "" {
		// Forge stores its messages in the JSON-encoded context column.
		parent, _ := genericAIDecodedValue(row["context"]).(map[string]any)
		values, ok = genericAIDecodedValue(parent[key]).([]any)
	}
	if !ok {
		return st.record(position, 0, row, time.Time{})
	}
	if row["role"] != nil {
		return nil
	}
	// A container can have its own cumulative usage, e.g. Zerostack.
	previous := st.sessionID
	defer func() { st.sessionID = previous }()
	meta := maps.Clone(row)
	delete(meta, key)
	delete(meta, "context")
	if err := st.record(position, -1, meta, time.Time{}); err != nil {
		return err
	}
	at := genericAITime(genericAIFind(meta, "updated_at", "updatedAt"))
	if at.IsZero() {
		at = genericAITime(genericAIFind(meta, genericAITimestampKeys()...))
	}
	for i, v := range values {
		if err := ctx.Err(); err != nil {
			return err
		}
		if child, ok := v.(map[string]any); ok {
			if err := st.record(position, i, child, at); err != nil {
				return err
			}
		}
	}
	return nil
}

func (st *genericStream) record(position string, part int, row map[string]any, parentTime time.Time) error {
	metadata := genericMetadata(row, 0)
	if metadata == nil {
		return nil
	}
	native := genericAIEventFromValue(metadata)
	// WakaTime may use a usage row's id as a session fallback. A message
	// identifier would break continuity and must stay in NativeKey instead.
	explicit := firstNonEmptyString(genericAITopLevelString(row, genericAISessionKeys()...), genericAIString(genericAIFind(metadata, genericAISessionKeys()...)))
	if row["type"] == "session" || part < 0 {
		st.sessionID = firstNonEmptyString(explicit, genericAIString(row["id"]))
	}
	session := firstNonEmptyString(explicit, st.sessionID)
	state := st.sessions[session]
	state.CWD = firstNonEmptyString(native.cwd, state.CWD)
	state.Model = firstNonEmptyString(native.model, state.Model)
	if session != "" {
		st.sessions[session] = state
	}
	event := GenericEvent{
		Position: position, Part: part, CWD: state.CWD,
		File: native.filePath, Tool: native.toolName,
		InputIncludesCache: st.provider.inputIncludesCache,
	}
	rec := &event.Record
	rec.Model = state.Model
	rec.SessionID = session
	rec.Timestamp = native.timestamp
	if rec.Timestamp.IsZero() && !parentTime.IsZero() {
		rec.Timestamp = parentTime
		event.ContainerTime = true
	}
	rec.NativeKey = genericAITopLevelString(row, "message_id", "messageId", "id")
	if msg, ok := row["message"].(map[string]any); ok {
		rec.NativeKey = firstNonEmptyString(genericAIString(msg["id"]), rec.NativeKey)
	}
	rec.TurnID = genericAITopLevelString(row, "turn_id", "turnId")
	if native.tokensFound {
		rec.Usage = genericUsage(metadata, st.provider)
	}
	if part >= 0 {
		event.Text = genericUserText(row)
	}
	switch {
	case event.Text != "":
		rec.Kind = "message"
		rec.Role = "user"
	case rec.Usage != nil:
		rec.Kind = "usage"
	case event.Tool != "" || event.File != "":
		rec.Kind = "tool"
	default:
		return nil
	}
	return st.emit(event)
}
