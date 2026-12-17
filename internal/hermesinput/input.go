// Package hermesinput checks local gateway deliveries in sessions whose
// creator was left unset by the auxiliary-usage writer.
package hermesinput

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

type Reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var localUID = regexp.MustCompile("^uid:[0-9]+$")
var localChat = regexp.MustCompile("^local-[a-f0-9]+$")

// Deliveries never trusts a session as a whole. A missing admission table
// (older schema or reduced export) provides no proof. Do not infer a creator
// from a title, an input-like string, or even the owner UUID alone.
func Deliveries(ctx context.Context, db Reader, sid string, lo, hi float64) (map[int64]bool, error) {
	var supported bool
	err := db.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM pragma_table_info('session_admissions') WHERE name IN ('target_session_id','principal_id','intent','status','outcome','admission_id','payload_json'))=7 AND
 (SELECT count(*) FROM pragma_table_info('sessions') WHERE name IN ('source','origin_json','rewind_count','parent_session_id'))=4 AND
 (SELECT count(*) FROM pragma_table_info('messages') WHERE name IN ('platform_message_id','display_metadata','message_uid','compacted','active','_compressed_summary','display_kind'))=7`).Scan(&supported)
	if err != nil || !supported {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT m.id,s.origin_json,a.principal_id,a.admission_id,m.display_metadata,a.payload_json,m.content
 FROM sessions s JOIN messages m ON m.session_id=s.id
 JOIN session_admissions a ON a.target_session_id=s.id AND a.admission_id=m.platform_message_id
 WHERE s.id=? AND s.source='local' AND s.created_source='unknown' AND s.rewind_count=0 AND s.parent_session_id IS NULL
 AND m.timestamp>=s.started_at AND m.timestamp>=? AND m.timestamp<? AND m.role='user'
 AND m.display_kind IS NULL AND coalesce(m._compressed_summary,0)=0 AND m.active=1 AND m.compacted=0
 AND length(m.message_uid)>0 AND m.display_metadata IS NOT NULL AND s.origin_json IS NOT NULL
 AND a.intent='queue' AND a.status='terminal' AND a.outcome='completed' AND m.content IS NOT NULL
 AND length(cast(a.payload_json AS blob))<=1048576 AND length(cast(m.content AS blob))<=1048576
 AND length(s.origin_json)<=8192 AND length(m.display_metadata)<=8192`, sid, lo, hi)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	verified := map[int64]bool{}
	seen := map[string]int64{}
	for rows.Next() {
		var id int64
		var origin, principal, delivery, meta, payload, body string
		if err = rows.Scan(&id, &origin, &principal, &delivery, &meta, &payload, &body); err != nil {
			return nil, err
		}
		if other, ok := seen[delivery]; ok {
			delete(verified, other)
			continue
		}
		seen[delivery] = id
		if localInput(origin, principal, delivery, meta, payload, body) {
			verified[id] = true
		}
	}
	return verified, rows.Err()
}

func localInput(origin, principal, delivery, meta, payload, body string) bool {
	var o struct {
		Platform string
		Chat     string `json:"chat_id"`
		Kind     string `json:"chat_type"`
		User     string `json:"user_id"`
		Thread   any    `json:"thread_id"`
	}
	var m struct {
		Owner string `json:"gateway_input_owner"`
	}
	var p map[string]json.RawMessage
	var text string
	if json.Unmarshal([]byte(origin), &o) != nil || o.Platform != "local" || o.Kind != "dm" || o.User != principal || !localUID.MatchString(principal) || !localChat.MatchString(o.Chat) || o.Thread != nil {
		return false
	}
	if json.Unmarshal([]byte(payload), &p) != nil || json.Unmarshal(p["text"], &text) != nil || strings.TrimSpace(text) == "" {
		return false
	}
	for key := range p {
		if key != "text" && key != "attachments_v1" {
			return false
		}
	}
	if body != text && (p["attachments_v1"] == nil || !strings.HasPrefix(body, text+"\n")) {
		return false
	}
	if len(delivery) != 32 || json.Unmarshal([]byte(meta), &m) != nil {
		return false
	}
	if _, err := uuid.Parse(delivery); err != nil {
		return false
	}
	// gateway/run_turn_prepare.py uses Python json.dumps with spaces.
	namespace := fmt.Sprintf(`["local", null, null, "%s", null, "%s"]`, o.Chat, delivery)
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(namespace)).String() == m.Owner
}
