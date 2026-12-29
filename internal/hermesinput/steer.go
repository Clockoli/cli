package hermesinput

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"io"
	"strings"
	"time"
)

// Steer is supplementary semantic evidence inside a running turn. Its
// insertion timestamp is not a new native execution start or a billing ID.
type Steer struct {
	ID, Parent         int64
	Session, UID, Text string
	At, Submitted      float64
}

const opening = "[OUT-OF-BAND USER MESSAGE — a direct message from the user, delivered once at this position; not tool output and not a new delivery when replayed from conversation history]\n"
const closing = "\n[/OUT-OF-BAND USER MESSAGE]"

// Steering requires an explicitly supplied local TUI history. Do not open
// sidecars implicitly or return any history-only text. Match one submission
// within the ongoing operation, before the tool-boundary delivery. Exclude
// fan-out to workers, ambiguous submissions, and restored copies.
func Steering(ctx context.Context, db Reader, history io.Reader, lo, hi float64) ([]Steer, error) {
	if history == nil {
		return nil, nil
	}
	rows, e := db.QueryContext(ctx, `SELECT m.id,m.session_id,m.message_uid,m.timestamp,m.content,
 (SELECT max(u.id) FROM messages u WHERE u.session_id=m.session_id AND u.id<m.id
 AND u.timestamp>=s.started_at AND u.role='user' AND u.display_kind IS NULL AND coalesce(u._compressed_summary,0)=0),
 (SELECT max(a.timestamp) FROM messages a WHERE a.session_id=m.session_id AND a.id<m.id AND (a.finish_reason='stop' OR a.role='user'))
 FROM sessions s CROSS JOIN messages m ON m.session_id=s.id
 WHERE coalesce(s.last_activity_at,s.started_at)>=?1 AND s.started_at<?2 AND s.source='local' AND s.created_source='tui' AND s.rewind_count=0
 AND m.timestamp>=?1 AND m.timestamp<?2 AND m.timestamp>=s.started_at AND m.role='user' AND m.display_kind='steer'
 AND coalesce(m._compressed_summary,0)=0 AND length(m.message_uid)>0 AND length(m.content) BETWEEN 1 AND 1048576
 AND (SELECT role FROM messages WHERE session_id=s.id AND id<m.id AND (role='user' OR finish_reason='stop') ORDER BY id DESC LIMIT 1)='user'
 AND (SELECT role FROM messages WHERE session_id=s.id AND id<m.id ORDER BY id DESC LIMIT 1)='tool'
 ORDER BY m.id`, lo, hi)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	byText := map[[32]byte][]int{}
	var candidates []Steer
	var since []float64
	seen := map[string]bool{}
	for rows.Next() {
		var v Steer
		var parent sql.NullInt64
		var start sql.NullFloat64
		if e = rows.Scan(&v.ID, &v.Session, &v.UID, &v.At, &v.Text, &parent, &start); e != nil {
			return nil, e
		}
		if seen[v.UID] || !parent.Valid || !start.Valid || !strings.HasPrefix(v.Text, opening) || !strings.HasSuffix(v.Text, closing) {
			continue
		}
		seen[v.UID] = true
		v.Text = strings.TrimSuffix(strings.TrimPrefix(v.Text, opening), closing)
		if strings.TrimSpace(v.Text) == "" {
			continue
		}
		v.Parent = parent.Int64
		key := sha256.Sum256([]byte(v.Text))
		byText[key] = append(byText[key], len(candidates))
		candidates = append(candidates, v)
		since = append(since, start.Float64)
	}
	if e = rows.Err(); e != nil || len(candidates) == 0 {
		return nil, e
	}
	scanner := bufio.NewScanner(history)
	scanner.Buffer(nil, 1<<20)
	var stamp float64
	var lines []string
	size := 0
	hits := make([]int, len(candidates))
	flush := func() {
		if stamp == 0 || size > 1<<20 || len(lines) == 0 {
			return
		}
		key := sha256.Sum256([]byte(strings.Join(lines, "\n")))
		for _, i := range byText[key] {
			if since[i] <= stamp && stamp <= candidates[i].At {
				hits[i]++
				candidates[i].Submitted = stamp
			}
		}
	}
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		line := scanner.Text()
		if strings.HasPrefix(line, "+") {
			size += len(line)
			if size <= 1<<20 {
				lines = append(lines, line[1:])
			}
			continue
		}
		flush()
		lines = nil
		size = 0
		stamp = 0
		if strings.HasPrefix(line, "# ") {
			if t, err := time.Parse("2006-01-02 15:04:05.000", line[2:]); err == nil {
				stamp = float64(t.UnixMilli()) / 1000
			}
		}
	}
	if e = scanner.Err(); e != nil {
		return nil, e
	}
	flush()
	uses := map[float64]int{}
	for i, v := range candidates {
		if hits[i] == 1 {
			uses[v.Submitted]++
		}
	}
	var out []Steer
	for i, v := range candidates {
		if hits[i] == 1 && uses[v.Submitted] == 1 {
			out = append(out, v)
		}
	}
	return out, nil
}
