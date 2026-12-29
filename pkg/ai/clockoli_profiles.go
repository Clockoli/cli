package ai

// A profile is a decoder, never a source grant.
var genericProfiles = []genericProfile{
	{Kimi{}, []sourceRule{
		{File: "wire.jsonl", Folder: true, Clock: clock{"timestamp", seconds}, Kind: "message.type", Rules: []eventRule{
			{When: "TurnBegin", Text: "message.payload.user_input", Begin: true},
			{When: "SteerInput", Text: "message.payload.user_input", Interrupt: true},
			{When: "TurnEnd", End: true},
			{When: "StatusUpdate", ID: "message.payload.message_id", Usage: counterRule{Mode: step, Root: "message.payload.token_usage", Input: "input_other", Read: "input_cache_read", Write: "input_cache_creation", Output: "output", Layout: separate, OptionalCache: true}},
			{When: "StepInterrupted", Interrupt: true},
		}},
	}},
	{CursorAgent{}, []sourceRule{
		{File: ".jsonl", Session: "session_id|conversationId", Role: "role", Clock: clock{"timestamp", millis}, Rules: []eventRule{
			{Role: "user", Text: "message.content|content", QueryWrapper: true, ID: "id"},
		}},
		{Table: "ai_code_hashes", Session: "conversationId", Clock: clock{"timestamp", millis}, Rules: []eventRule{{ID: "hash", Model: "model"}}},
	}},
	{KiloCode{}, []sourceRule{
		{File: "ui_messages.json", Folder: true, Clock: clock{"ts", millis}, Kind: "say", Rules: []eventRule{
			{When: "text", FirstOnly: true, Text: "text"},
			{When: "user_feedback", Text: "text"},
			{When: "api_req_started", Usage: counterRule{Mode: replacement, Root: "text", Embedded: true, Input: "tokensIn", Output: "tokensOut", Read: "cacheReads", Write: "cacheWrites", Layout: inclusive}},
		}},
	}},
	{Droid{}, []sourceRule{
		{File: ".jsonl", Header: "session", Session: "sessionId|session_id", Kind: "type", Role: "message.role", Clock: clock{"timestamp", iso}, Rules: []eventRule{
			{When: "session", ID: "id"},
			{When: "message", Role: "user", ID: "id", Text: "message.content"},
			{When: "message", Role: "assistant", Model: "message.model", ID: "message.id|id", Usage: counterRule{Mode: step, Root: "message.usage", Input: "input_tokens", Read: "cache_read_input_tokens", Write: "cache_creation_input_tokens", Output: "output_tokens", Layout: separate}},
		}},
	}},
	{ClineCLI{}, []sourceRule{
		{File: ".messages.json", Session: "sessionId|session_id", Container: true, Lead: "agent", Role: "role", Clock: clock{"ts", millis}, Rules: []eventRule{
			{Role: "user", Text: "content", ID: "id"},
			{Role: "assistant", ID: "id", Model: "modelInfo.id", Usage: counterRule{Mode: step, Root: "metrics", Input: "inputTokens", Output: "outputTokens", Read: "cacheReadTokens", Write: "cacheWriteTokens", Reason: "reasoningTokenCount", Layout: inclusive, OutputExcludesReason: true}},
		}},
	}},
	{Forge{}, []sourceRule{
		{Table: "conversations", Container: true, Session: "conversation_id", Role: "message.text.role|text.role", Rules: []eventRule{
			{Role: "User", Text: "message.text.raw_content|text.raw_content|message.text.content|text.content", Model: "message.text.model|text.model"},
			{Role: "Assistant", Model: "message.text.model|text.model", Usage: counterRule{Mode: step, Root: "usage", Input: "prompt_tokens", Read: "cached_tokens", Output: "completion_tokens", Total: "total_tokens", Layout: inclusive, Actual: true}},
		}},
	}},
	{MistralVibe{}, []sourceRule{
		{File: "messages.jsonl", Folder: true, Role: "role", Rules: []eventRule{{Role: "user", Text: "content", ID: "message_id"}}},
		{File: "meta.json", Session: "session_id", Clock: clock{"end_time", iso}, Rules: []eventRule{
			{Model: "config.active_model", Usage: counterRule{Mode: snapshot, Root: "stats", Input: "session_prompt_tokens", Read: "session_cached_tokens", Output: "session_completion_tokens", Layout: inclusive}},
		}},
	}},
}

func init() {
	genericProfiles = append(genericProfiles, genericProfile{Codebuff{}, []sourceRule{
		{File: "chat-messages.json", Folder: true, Role: "variant", Clock: clock{"timestamp", iso}, Rules: []eventRule{
			{Role: "user", ID: "id", Text: "content"},
		}},
	}})
	genericProfiles = append(genericProfiles, genericProfile{OMP{}, []sourceRule{
		{File: ".jsonl", Header: "session", Kind: "type", Role: "message.role", Clock: clock{"timestamp", iso}, Rules: []eventRule{
			{When: "session", ID: "id"},
			{When: "message", Role: "user", ID: "id", Text: "message.content"},
			{When: "message", Role: "assistant", ID: "id", Model: "message.model", Usage: counterRule{Mode: step, Root: "message.usage", Input: "input", Read: "cacheRead", Write: "cacheWrite", Output: "output", Total: "totalTokens", Layout: separate}},
		}},
	}})
	genericProfiles = append(genericProfiles, genericProfile{Crush{}, []sourceRule{
		{Table: "sessions", Session: "id", Parent: "parent_session_id", Rules: []eventRule{{ID: "id"}}},
		{Table: "messages", Summary: "is_summary_message", Session: "session_id", Role: "role", Clock: clock{"created_at", seconds}, Rules: []eventRule{
			{Role: "user", ID: "id", Text: "parts", BlockText: "data.text"},
			{Role: "assistant", ID: "id", Model: "model"},
		}},
	}})
}

// Additional reviewed shapes. Sharing a wire format never shares an origin proof.
func init() {
	wire, _ := selectedProfile("kimi")
	ui, _ := selectedProfile("kilocode")
	chat := func(file, table string) sourceRule {
		return sourceRule{File: file, Table: table, Session: "session_id|thread_id|conversation_id", Role: "role", Clock: clock{"timestamp", millis}, Rules: []eventRule{{Role: "user", Text: "content"}}}
	}
	doc := []sourceRule{
		{File: ".json", Session: "id|session_id", Clock: clock{"updated_at", iso}, Rules: []eventRule{{Model: "model", Usage: counterRule{Mode: snapshot, Input: "total_input_tokens", Output: "total_output_tokens", Layout: inclusive}}}},
		{File: ".json", Children: "messages", Container: true, Session: "id|session_id", Role: "role", Rules: []eventRule{{Role: "user", Text: "content"}}},
	}
	genericProfiles = append(genericProfiles,
		genericProfile{KimiCode{}, wire.Sources}, genericProfile{IBMBob{}, ui.Sources},
		genericProfile{Zerostack{}, doc}, genericProfile{CodeWhale{}, doc},
		genericProfile{Mux{}, []sourceRule{chat("chat.jsonl", "")}},
		genericProfile{OpenDesign{}, []sourceRule{chat("events.jsonl", "")}},
		genericProfile{QuickDesk{}, []sourceRule{chat(".jsonl", ""), chat("", "messages")}},
		genericProfile{Zed{}, []sourceRule{chat("", "messages")}},
		genericProfile{Warp{}, []sourceRule{chat("", "messages")}},
		genericProfile{Devin{}, []sourceRule{{File: ".json", Session: "session_id", Container: true, Role: "role", Rules: []eventRule{{Role: "user", Text: "content"}}}}},
		genericProfile{LingTaiTUI{}, []sourceRule{{File: "token_ledger.jsonl", Session: "session_id", Clock: clock{"timestamp", millis}, Rules: []eventRule{{Model: "model", Usage: counterRule{Mode: step, Input: "input_tokens", Output: "output_tokens", Layout: inclusive}}}}}},
		genericProfile{ZCode{}, []sourceRule{
			{Table: "part", Session: "session_id", Clock: clock{"timestamp", millis}, Rules: []eventRule{{ID: "id", Text: "prompt", Model: "model"}}},
			{Table: "message", Session: "session_id", Clock: clock{"timestamp", millis}, Rules: []eventRule{{ID: "id", Model: "model", Usage: counterRule{Mode: step, Input: "input", Read: "cached", Output: "output", Layout: separate, OptionalCache: true}}}},
		}},
	)
}
