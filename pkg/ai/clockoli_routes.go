package ai

import (
	"path/filepath"
	"strings"
)

func (r sourceRule) format() string {
	if r.Table != "" {
		return "sqlite"
	}
	if strings.HasSuffix(r.File, ".jsonl") {
		return "jsonl"
	}
	return "json"
}

type queryPlan struct{ table, q string }
type databaseRoute struct {
	file    string
	queries []queryPlan
}

var chatRows = []queryPlan{{"messages", "SELECT session_id,role,content,timestamp FROM messages ORDER BY rowid"}}

// SQL is fixed by the profile. Never accept a table or expression from a grant.
var databases = map[string]databaseRoute{
	(Crush{}).Name(): {"crush.db", []queryPlan{
		{"sessions", "SELECT id,parent_session_id,channel FROM sessions ORDER BY id"},
		{"messages", "SELECT id,session_id,role,CASE WHEN role='user' THEN CASE WHEN length(CAST(parts AS blob))<=10485760 THEN parts END ELSE '[]' END AS parts,model,created_at,is_summary_message FROM messages WHERE role IN ('user','assistant') ORDER BY created_at,id"},
	}},
	(CursorAgent{}).Name(): {"ai-code-tracking.db", []queryPlan{{"ai_code_hashes", "SELECT conversationId,hash,model,timestamp FROM ai_code_hashes ORDER BY rowid"}}},
	(Forge{}).Name():       {".forge.db", []queryPlan{{"conversations", "SELECT conversation_id,context FROM conversations ORDER BY conversation_id"}}},
	(ZCode{}).Name():       {"db.sqlite", []queryPlan{{"session", ""}, {"message", "upstream"}, {"part", "upstream"}}},
	(Zed{}).Name():         {"threads.db", chatRows},
	(Warp{}).Name():        {"warp.sqlite", chatRows},
	(QuickDesk{}).Name():   {"messages.db", chatRows},
}

func (p genericProfile) formatFor(path string) string {
	if route, ok := databases[p.Parser.Name()]; ok && filepath.Base(path) == route.file {
		return "sqlite"
	}
	for _, r := range p.Sources {
		if r.accepts(path, "") {
			return r.format()
		}
	}
	return ""
}
