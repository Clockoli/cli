//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"time"
)

// ReadHermesWorkerReasoning reads the initial configuration of closed,
// non-interactive delegated workers. A child gets its own immutable launch
// settings. Decline split routes, changes of lifecycle, and mixed billing
// scope. The caller must bind the physical session to an existing worker
// operation using the exact native close, independently of this metadata.
func ReadHermesWorkerReasoning(ctx context.Context, path string, start, end time.Time, visit func(session, model, effort string, closed int64)) error {
	return withHermesReadTx(ctx, path, func(tx *sql.Tx) error {
		var supported bool
		if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM pragma_table_info('sessions') WHERE name IN
 ('created_source','model_config','runtime_generation','rewind_count','billing_provider','billing_base_url','billing_mode','api_call_count'))=8
 AND (SELECT count(*) FROM pragma_table_info('messages') WHERE name IN ('display_kind','_compressed_summary'))=2
 AND (SELECT count(*) FROM pragma_table_info('session_model_usage') WHERE name IN
 ('task','first_seen','last_seen','billing_provider','billing_base_url','billing_mode','api_call_count'))=7`).Scan(&supported); err != nil || !supported {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT s.id,s.model,
 CASE WHEN json_extract(s.model_config,'$.reasoning_config.enabled')=0 THEN 'disabled'
      ELSE coalesce(json_extract(s.model_config,'$.reasoning_config.effort'),'') END,s.ended_at
 FROM sessions s JOIN session_model_usage u ON u.session_id=s.id AND u.api_call_count>0
 WHERE s.ended_at>=? AND s.ended_at<? AND s.ended_at>=s.started_at AND s.end_reason='agent_close'
 AND s.source='subagent' AND s.created_source='subagent' AND s.rewind_count=0 AND s.runtime_generation=0
 AND json_valid(s.model_config) AND json_extract(s.model_config,'$._delegate_from')=s.parent_session_id
 AND json_type(s.model_config,'$.reasoning_config.enabled') IN ('true','false')
 AND u.task='' AND u.model=s.model AND u.api_call_count=s.api_call_count
 AND u.billing_provider=s.billing_provider AND u.billing_base_url IS s.billing_base_url AND u.billing_mode=s.billing_mode
 AND u.first_seen>=s.started_at AND u.last_seen>=u.first_seen AND u.last_seen<=s.ended_at
 AND NOT EXISTS(SELECT 1 FROM session_model_usage other WHERE other.session_id=s.id AND other.api_call_count>0
   AND (other.model<>u.model OR other.billing_provider IS NOT u.billing_provider OR other.billing_base_url IS NOT u.billing_base_url
      OR other.billing_mode IS NOT u.billing_mode OR other.task<>u.task))
 AND NOT EXISTS(SELECT 1 FROM sessions child WHERE child.parent_session_id=s.id)
 AND (SELECT count(*) FROM messages m WHERE m.session_id=s.id AND m.role='user'
  AND m.display_kind IS NULL AND coalesce(m._compressed_summary,0)=0)=1
 AND NOT EXISTS(SELECT 1 FROM messages m WHERE m.session_id=s.id AND m.display_kind='steer')`,
			float64(start.UnixMilli())/1000, float64(end.UnixMilli())/1000)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var session, model, effort string
			var ended float64
			if err := rows.Scan(&session, &model, &effort, &ended); err != nil {
				return err
			}
			closed, err := localHermesPageTime(ended)
			if err != nil {
				return err
			}
			visit(session, model, effort, closed.UnixMilli())
		}
		return rows.Err()
	})
}
