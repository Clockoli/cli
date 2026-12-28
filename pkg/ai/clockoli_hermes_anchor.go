//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The native usage anchor is a single response's combined prompt and output
// measurement. It is overwritten by subsequent responses and has no cache
// split. Use it only with the entire matching persisted transcript prefix,
// the final native billing update and a verified local lifecycle owner.
func hermesAnchoredUsage(ctx context.Context, tx *sql.Tx, sid string, start, end time.Time, direct map[int64]string, spans []HermesInterval) (*HermesSessionUsage, error) {
	if len(direct) == 0 || len(spans) == 0 {
		return nil, nil
	}
	var supported bool
	if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM pragma_table_info('messages') WHERE name IN ('active','compacted','_compressed_summary','api_content','tool_calls','tool_call_id','message_uid'))=7
 AND (SELECT count(*) FROM pragma_table_info('sessions') WHERE name IN ('created_source','model_config','rewind_count'))=3
 AND (SELECT count(*) FROM pragma_table_info('session_model_usage') WHERE name IN ('task','last_seen','billing_provider'))=3`).Scan(&supported); err != nil || !supported {
		return nil, err
	}
	var raw string
	var billed float64
	err := tx.QueryRowContext(ctx, `SELECT json_extract(s.model_config,'$._usage_anchor'), b.last_seen
 FROM sessions s JOIN session_model_usage b ON b.session_id=s.id AND b.task=''
 WHERE s.id=?1 AND s.created_source='tui' AND s.rewind_count=0
 AND s.started_at<?2 AND s.ended_at>=b.last_seen AND s.ended_at<?3
 AND CASE WHEN json_valid(s.model_config) THEN
   json_type(s.model_config,'$._usage_anchor')='object'
   AND json_extract(s.model_config,'$.gateway_runtime.api_mode')='codex_responses'
   AND json_extract(s.model_config,'$.gateway_runtime.fallback_active')=0 END
 AND b.billing_provider='openai-codex'
 AND (SELECT count(*) FROM session_model_usage z WHERE z.session_id=s.id AND z.task='')=1`,
		sid, float64(start.UnixMilli())/1000, float64(end.UnixMilli())/1000).Scan(&raw, &billed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var a struct {
		Count  int    `json:"base_count"`
		Role   string `json:"base_last_role"`
		Last   string `json:"base_last_fp"`
		Prefix string `json:"base_prefix_fp"`
		Prompt int64  `json:"prompt_tokens"`
		Output *int64 `json:"completion_tokens"`
	}
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &a) != nil || a.Count <= 0 || a.Count > 8192 ||
		len(a.Last) != 64 || len(a.Prefix) != 64 || a.Prompt <= 0 || a.Output == nil || *a.Output < 0 {
		return nil, nil
	}
	usage := hermesOwnedUsage(ctx, tx, sid, nil, end)
	if usage == nil || usage.Model == "" || *a.Output > usage.Counters[3] ||
		a.Prompt-usage.Counters[0] > usage.Counters[1] || usage.Counters[2] != 0 ||
		a.Prompt > (1<<53-1)-*a.Output {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `WITH prefix AS (
 SELECT id,timestamp,role,content,api_content,tool_call_id,tool_calls,display_kind,_compressed_summary,message_uid,finish_reason,
 octet_length(coalesce(content,''))+octet_length(coalesce(api_content,''))+octet_length(coalesce(tool_calls,'')) AS bytes
 FROM messages WHERE session_id=? AND active=1 AND coalesce(compacted,0)=0 ORDER BY id LIMIT ?
 )
 SELECT id,timestamp,role,CASE WHEN bytes<=16777216 THEN content END,
 CASE WHEN bytes<=16777216 THEN api_content END,tool_call_id,
 CASE WHEN bytes<=16777216 THEN tool_calls END,coalesce(display_kind,''),coalesce(_compressed_summary,0),
 coalesce(message_uid,''),coalesce(finish_reason,''),bytes FROM prefix ORDER BY id`, sid, a.Count+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prefix := make([][2]string, 0, a.Count)
	var owner string
	var bytesRead int64
	var prior float64
	for rows.Next() {
		var id, size int64
		var ts float64
		var role, display, uid, finish string
		var content, apiContent, callID, calls sql.NullString
		var summary bool
		if err := rows.Scan(&id, &ts, &role, &content, &apiContent, &callID, &calls, &display, &summary, &uid, &finish, &size); err != nil {
			return nil, err
		}
		bytesRead += size
		if bytesRead > 16<<20 {
			return nil, nil
		}
		if len(prefix) == a.Count {
			if role != "assistant" || uid == "" || summary || display != "" ||
				(finish != "stop" && finish != "tool_calls") || ts < prior || billed < ts || billed-ts >= 1 || owner == "" {
				return nil, nil
			}
			when, err := localHermesPageTime(ts)
			if err != nil {
				return nil, err
			}
			for _, span := range spans {
				if span.Evidence == owner && span.Start <= when.UnixMilli() && span.End >= when.UnixMilli() && span.Usage == nil {
					return &HermesSessionUsage{SessionID: sid, SnapshotMS: when.UnixMilli(), Evidence: []string{owner},
						Usage: usage, AnchorTotal: a.Prompt + *a.Output, AnchorOutput: *a.Output}, nil
				}
			}
			return nil, nil
		}
		if role == "user" {
			owner = ""
			if !summary && (display == "" || display == "steer") {
				owner = direct[id]
			}
		}
		msg := map[string]any{"role": role}
		for key, field := range map[string]sql.NullString{"content": content, "api_content": apiContent, "tool_call_id": callID} {
			if field.Valid {
				msg[key] = field.String
			}
		}
		if calls.Valid {
			var v any
			decoder := json.NewDecoder(bytes.NewBufferString(calls.String))
			decoder.UseNumber()
			if !json.Valid([]byte(calls.String)) || decoder.Decode(&v) != nil {
				return nil, nil
			}
			if v != nil {
				msg["tool_calls"] = v
			}
		}
		fp, err := hermesAnchorFingerprint(msg)
		if err != nil {
			return nil, err
		}
		prefix = append(prefix, [2]string{role, fp})
		prior = ts
		if len(prefix) == a.Count {
			fpPrefix, err := hermesAnchorFingerprint(prefix)
			if err != nil {
				return nil, err
			}
			if fp != a.Last || role != a.Role || fpPrefix != a.Prefix {
				return nil, nil
			}
		}
	}
	return nil, rows.Err()
}

// Mirror Hermes' compact, sorted, ASCII JSON for the persisted message
// fields. Unsupported representations produce a digest mismatch.
func hermesAnchorFingerprint(v any) (string, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return "", err
	}
	var ascii bytes.Buffer
	for _, r := range string(bytes.TrimSuffix(encoded.Bytes(), []byte{'\n'})) {
		switch {
		case r < 0x7f:
			ascii.WriteByte(byte(r))
		case r <= 0xffff:
			fmt.Fprintf(&ascii, `\u%04x`, r)
		default:
			r -= 0x10000
			fmt.Fprintf(&ascii, `\u%04x\u%04x`, 0xd800+r>>10, 0xdc00+r&0x3ff)
		}
	}
	h := sha256.Sum256(ascii.Bytes())
	return hex.EncodeToString(h[:]), nil
}
