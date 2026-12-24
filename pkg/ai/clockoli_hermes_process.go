//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

var hermesProcessID = regexp.MustCompile(`^proc_[a-zA-Z0-9_]{1,64}$`)

// Discover bounded structured terminal launch results in the original
// observation's native session. The next direct request is the ownership
// boundary. System callbacks are transparent, including during compaction.
func hermesBackground(ctx context.Context, tx *sql.Tx, path string, m LocalHermesDateMessage, end time.Time) ([]HermesInterval, error) {
	var supported bool
	if err := tx.QueryRowContext(ctx, "SELECT count(*)=4 FROM pragma_table_info('messages') WHERE name IN ('tool_calls','tool_call_id','tool_name','display_kind')").Scan(&supported); err != nil || !supported {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT json_extract(content,'$.session_id'), tool_call_id, timestamp
 FROM messages WHERE session_id=?1 AND id>?2 AND timestamp>=?3 AND timestamp<?4 AND role='tool'
 AND tool_name='terminal' AND coalesce(tool_call_id,'')<>''
 AND CASE WHEN octet_length(content)<=65536 AND json_valid(content) THEN
   json_type(content,'$.session_id')='text' AND json_extract(content,'$.session_id') LIKE 'proc_%'
   AND ((json_extract(content,'$.output')='Background process started' AND json_extract(content,'$.exit_code')=0)
     OR (json_extract(content,'$.status')='yielded_to_background' AND json_type(content,'$.exit_code')='null')) END
 AND id<coalesce((SELECT min(u.id) FROM messages u WHERE u.session_id=?1 AND u.id>?2
  AND u.role='user' AND coalesce(u.display_kind,'') NOT IN ('process_complete','async_delegation_complete')),9223372036854775807)
 ORDER BY id LIMIT 257`, m.SessionID, m.ID, float64(m.Timestamp.UnixMilli())/1000, float64(end.UnixMilli())/1000)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type launch struct {
		process, call string
		at            float64
	}
	var launches []launch
	for rows.Next() {
		var l launch
		if err := rows.Scan(&l.process, &l.call, &l.at); err != nil {
			return nil, err
		}
		launches = append(launches, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(launches) > 256 {
		slog.Debug("Hermes background reconciliation", "reason", "launch_page_limit")
		return nil, nil
	}
	if len(launches) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, nil
	}
	defer root.Close()
	safe := true
	for _, dir := range []string{"logs", filepath.Join("logs", "process-results")} {
		info, e := root.Lstat(dir)
		safe = safe && e == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
	}
	seen := map[string]bool{}
	var result []HermesInterval
	for _, l := range launches {
		if !hermesProcessID.MatchString(l.process) || len(l.call) > 256 || seen[l.process] {
			continue
		}
		seen[l.process] = true
		// A process name alone is insufficient. Require an original terminal
		// call and exactly one dispatch identity within this physical session.
		var dispatches, calls int
		var callAt sql.NullFloat64
		err := tx.QueryRowContext(ctx, `SELECT count(DISTINCT tool_call_id) FROM messages
 WHERE session_id=? AND role='tool' AND tool_name='terminal' AND
 CASE WHEN octet_length(content)<=65536 AND json_valid(content) THEN json_extract(content,'$.session_id')=? END`, m.SessionID, l.process).Scan(&dispatches)
		if err != nil {
			return nil, err
		}
		if dispatches != 1 {
			slog.Debug("Hermes background reconciliation", "reason", "ambiguous_dispatch")
			continue
		}
		err = tx.QueryRowContext(ctx, `SELECT count(DISTINCT timestamp),min(timestamp) FROM messages
 WHERE session_id=? AND id>? AND role='assistant' AND timestamp<=? AND
 EXISTS(SELECT 1 FROM json_each(CASE WHEN octet_length(tool_calls)<=262144 AND json_valid(tool_calls) THEN tool_calls ELSE '[]' END) v
 WHERE CASE WHEN v.type='object' THEN json_extract(v.value,'$.id')=? AND json_extract(v.value,'$.function.name')='terminal' END)`,
			m.SessionID, m.ID, l.at, l.call).Scan(&calls, &callAt)
		if err != nil {
			return nil, err
		}
		if calls != 1 || !callAt.Valid {
			continue
		}
		span := HermesInterval{SessionID: m.SessionID, Background: l.process + "\x00" + l.call}
		if safe {
			span.Start, span.End = readHermesProcessResult(root, m.SessionID, l.process, callAt.Float64, l.at, end)
		}
		if span.End == 0 {
			slog.Debug("Hermes background reconciliation", "reason", "terminal_receipt_unavailable")
		}
		// A live dispatch without a terminal receipt supplies identity only.
		// The ledger can preserve a previously proved interval after pruning.
		result = append(result, span)
	}
	return result, nil
}

func readHermesProcessResult(root *os.Root, session, process string, callAt, dispatchAt float64, cutoff time.Time) (int64, int64) {
	name := filepath.Join("logs", "process-results", process+".json")
	st, err := root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 256<<10 {
		return 0, 0
	}
	f, err := root.Open(name)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !os.SameFile(st, before) {
		return 0, 0
	}
	data, err := io.ReadAll(io.LimitReader(f, (256<<10)+1))
	if err != nil || int64(len(data)) != st.Size() {
		return 0, 0
	}
	after, err := f.Stat()
	if err != nil || !after.ModTime().Equal(st.ModTime()) || after.Size() != st.Size() {
		return 0, 0
	}
	var terminal struct {
		ID      string  `json:"id"`
		Session string  `json:"parent_session_id"`
		Start   float64 `json:"started_at"`
		Exit    *int    `json:"exit_code"`
		Reason  string  `json:"completion_reason"`
	}
	if err := json.Unmarshal(data, &terminal); err != nil || terminal.ID != process || terminal.Session != session ||
		terminal.Exit == nil || terminal.Start < callAt-.001 || terminal.Start > dispatchAt+.001 ||
		(terminal.Reason != "exited" && terminal.Reason != "killed") {
		return 0, 0
	}
	// Hermes writes this atomic result on exit. The file contains no end
	// field: its native write time is an observed receipt bound, not the
	// later notification timestamp or a CPU-time measurement.
	finished := st.ModTime()
	start, err := localHermesPageTime(terminal.Start)
	if err != nil || !finished.After(start) || finished.After(cutoff) {
		return 0, 0
	}
	return start.UnixMilli(), finished.UnixMilli()
}
